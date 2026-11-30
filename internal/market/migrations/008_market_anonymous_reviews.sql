-- Anonymous reviews use a stable per-installation pseudonymous account.
-- The raw installation secret never reaches the database; only its SHA-256 hash
-- is used as the account id by the service.
ALTER TABLE market_users ADD COLUMN anonymous boolean NOT NULL DEFAULT false;
ALTER TABLE market_users ADD CONSTRAINT market_users_anonymous_shape CHECK (
  NOT anonymous OR (
    anonymous
    AND login = ''
    AND role = 'user'
    AND publisher_id = ''
    AND NOT official
  )
);
