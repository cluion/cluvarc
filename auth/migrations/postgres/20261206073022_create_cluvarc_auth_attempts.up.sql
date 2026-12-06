CREATE TABLE cluvarc_auth_attempts (
	key_hash VARCHAR(64) PRIMARY KEY,
	attempts INTEGER NOT NULL,
	window_start BIGINT NOT NULL
);
CREATE INDEX cluvarc_auth_attempts_window ON cluvarc_auth_attempts (window_start);
