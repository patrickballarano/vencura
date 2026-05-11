// Command vencura runs the API server.
//
// Wire-up: load config → logger → DB+migrations → sealer → chain client →
// repos → auth → notification service → services (user, wallet, friend,
// feed, tx) → HTTP router (with embedded SPA) → confirmation worker.
// Shuts down cleanly on SIGINT/SIGTERM.
package main

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"net"
	nethttp "net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/patrickballarano/vencura/service/internal/auth"
	"github.com/patrickballarano/vencura/service/internal/chain/ethereum"
	"github.com/patrickballarano/vencura/service/internal/config"
	vencrypto "github.com/patrickballarano/vencura/service/internal/crypto"
	venhttp "github.com/patrickballarano/vencura/service/internal/http"
	"github.com/patrickballarano/vencura/service/internal/logger"
	"github.com/patrickballarano/vencura/service/internal/repository/sqlite"
	"github.com/patrickballarano/vencura/service/pkg/feed"
	"github.com/patrickballarano/vencura/service/pkg/friend"
	"github.com/patrickballarano/vencura/service/pkg/notification"
	"github.com/patrickballarano/vencura/service/pkg/tx"
	"github.com/patrickballarano/vencura/service/pkg/user"
	"github.com/patrickballarano/vencura/service/pkg/wallet"
	"github.com/patrickballarano/vencura/service/internal/tokens"
	"github.com/patrickballarano/vencura/service/internal/tokens/etherscan"
	"github.com/patrickballarano/vencura/service/pkg/web"
)

func main() {
	if err := run(); err != nil {
		slog.Error("fatal", "err", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	log := logger.New(cfg.Log.Level, "json")
	slog.SetDefault(log)

	db, err := sqlite.Open(cfg.Database.URL)
	if err != nil {
		return err
	}
	defer db.Close()
	if err := sqlite.Migrate(db); err != nil {
		return err
	}

	kek, err := cfg.MasterKEKBytes()
	if err != nil {
		return err
	}
	sealer, err := vencrypto.NewSealer(kek)
	if err != nil {
		return err
	}

	dialCtx, dialCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer dialCancel()
	ch, err := ethereum.New(dialCtx, cfg.Chain.InfuraRPCURL, cfg.Chain.RateLimitRPS)
	if err != nil {
		return err
	}
	defer ch.Close()

	// Repos.
	users := sqlite.NewUserRepo(db)
	wallets := sqlite.NewWalletRepo(db)
	txs := sqlite.NewTxRepo(db)
	friendships := sqlite.NewFriendshipRepo(db)
	notifsRepo := sqlite.NewNotificationRepo(db)

	// Auth + crypto.
	hasher := auth.NewHasher(cfg.Auth.BcryptCost)
	issuer := auth.NewIssuer([]byte(cfg.Auth.JWTSecret), cfg.Auth.AccessTTL, cfg.Auth.RefreshTTL)

	// Notification service first — others depend on it as Notifier.
	notifSvc := notification.New(notifsRepo, log)

	// Token detector (optional — graceful degrade if key missing).
	var tokenDetector tokens.Detector = tokens.NoopDetector{}
	var tokenCache *tokens.Cache
	if cfg.Etherscan.APIKey != "" {
		etherscanClient := etherscan.New(etherscan.Config{
			APIKey:  cfg.Etherscan.APIKey,
			BaseURL: cfg.Etherscan.BaseURL,
			ChainID: cfg.Etherscan.ChainID,
			RPS:     cfg.Etherscan.RPS,
			Logger:  log,
		})
		tokenCache = tokens.NewCache(etherscanClient, cfg.Tokens.CacheTTL)
		tokenDetector = tokenCache
		log.Info("token detection enabled",
			"base_url", cfg.Etherscan.BaseURL, "chain_id", cfg.Etherscan.ChainID)
	} else {
		log.Warn("VENCURA_ETHERSCAN__API_KEY not set; ERC-20 token detection disabled (ETH balances still work)")
	}

	// Services.
	usvc := user.New(users, hasher, issuer)
	wsvc := wallet.New(wallets, ch, sealer).WithTokenDetector(tokenDetector)
	fsvc := friend.New(users, wallets, friendships, notifSvc)
	feedSvc := feed.New(txs, fsvc)
	tsvc := tx.New(wallets, txs, ch, sealer, log).WithFriends(fsvc, wallets)

	webFS, err := fs.Sub(web.FS, "static")
	if err != nil {
		return err
	}

	router := venhttp.NewRouter(venhttp.RouterDeps{
		DB: db, Chain: ch, WalletRepo: wallets,
		UserService: usvc, WalletSvc: wsvc, TxSvc: tsvc,
		FriendSvc: fsvc, FeedSvc: feedSvc, NotifSvc: notifSvc,
		JWTIssuer: issuer, Logger: log,
		CORSOrigins: cfg.Server.CORSOrigins, StaticFS: webFS,
	})

	// reqCtx is the parent of every incoming request's context. We cancel it
	// at shutdown to wake long-lived handlers (SSE streams) so srv.Shutdown
	// can drain them. Without this, http.Server.Shutdown waits the full
	// timeout because it intentionally does not cancel request contexts on
	// its own — see https://pkg.go.dev/net/http#Server.Shutdown.
	reqCtx, cancelRequests := context.WithCancel(context.Background())
	defer cancelRequests()

	srv := &nethttp.Server{
		Addr:              cfg.Server.ListenAddr,
		Handler:           router,
		BaseContext:       func(net.Listener) context.Context { return reqCtx },
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		// SSE responses are long-lived; don't impose a write timeout that
		// would kill them. The handler heartbeat keeps proxies happy.
		WriteTimeout: 0,
		IdleTimeout:  120 * time.Second,
	}

	rootCtx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	worker := tx.NewConfirmationWorker(txs, wallets, users, ch, notifSvc, log,
		cfg.Tx.ConfirmEvery, cfg.Tx.DropAfter)
	workerDone := make(chan struct{})
	go func() {
		worker.Run(rootCtx)
		close(workerDone)
	}()

	serverErr := make(chan error, 1)
	go func() {
		log.Info("server listening", "addr", cfg.Server.ListenAddr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, nethttp.ErrServerClosed) {
			serverErr <- err
		}
	}()

	select {
	case <-rootCtx.Done():
		log.Info("shutdown signal received")
	case err := <-serverErr:
		log.Error("server error", "err", err)
	}

	stop()
	// Cancel request contexts FIRST so long-lived handlers (SSE streams)
	// see <-r.Context().Done() and return. Then srv.Shutdown drains the
	// quick-finishing requests and closes the listener.
	cancelRequests()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		log.Error("server shutdown", "err", err)
	}
	<-workerDone
	return nil
}
