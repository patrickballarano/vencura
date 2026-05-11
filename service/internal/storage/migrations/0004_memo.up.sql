-- v3.4: per-transaction memo, optionally embedded on-chain.
--
-- memo            UTF-8 text, ≤256 bytes (validated app-side). NULL when absent.
-- memo_on_chain   1 if the memo was embedded in tx.Data (native send always,
--                 ERC-20 send when eth_call simulation passed); 0 otherwise.
--
-- Existing rows back-fill to NULL/0 — the SPA renders nothing for those.

ALTER TABLE transactions ADD COLUMN memo          TEXT;
ALTER TABLE transactions ADD COLUMN memo_on_chain INTEGER NOT NULL DEFAULT 0;
