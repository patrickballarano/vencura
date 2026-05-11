CREATE TABLE users (
  id            TEXT PRIMARY KEY,
  email         TEXT NOT NULL UNIQUE,
  password_hash TEXT NOT NULL,
  created_at    DATETIME NOT NULL,
  updated_at    DATETIME NOT NULL
);

CREATE TABLE wallets (
  id                 TEXT PRIMARY KEY,
  user_id            TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  name               TEXT NOT NULL,
  address            TEXT NOT NULL,
  encrypted_priv_key BLOB NOT NULL,
  key_nonce          BLOB NOT NULL,
  wrapped_dek        BLOB NOT NULL,
  dek_nonce          BLOB NOT NULL,
  created_at         DATETIME NOT NULL,
  UNIQUE(user_id, address)
);

CREATE INDEX idx_wallets_user ON wallets(user_id);

CREATE TABLE transactions (
  id            TEXT PRIMARY KEY,
  wallet_id     TEXT NOT NULL REFERENCES wallets(id) ON DELETE CASCADE,
  hash          TEXT NOT NULL UNIQUE,
  from_addr     TEXT NOT NULL,
  to_addr       TEXT NOT NULL,
  amount        TEXT NOT NULL,
  token_address TEXT,
  kind          TEXT NOT NULL,
  status        TEXT NOT NULL,
  block_number  INTEGER,
  gas_used      INTEGER,
  fee_wei       TEXT,
  error         TEXT,
  created_at    DATETIME NOT NULL,
  confirmed_at  DATETIME
);

CREATE INDEX idx_tx_wallet_created ON transactions(wallet_id, created_at DESC);
CREATE INDEX idx_tx_status_pending ON transactions(status) WHERE status = 'pending';
