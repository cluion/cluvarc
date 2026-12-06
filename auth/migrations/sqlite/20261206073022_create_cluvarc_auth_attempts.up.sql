CREATE TABLE cluvarc_auth_attempts (
	key_hash TEXT PRIMARY KEY,
	attempts INTEGER NOT NULL,
	window_start INTEGER NOT NULL
);
CREATE INDEX cluvarc_auth_attempts_window ON cluvarc_auth_attempts (window_start);
