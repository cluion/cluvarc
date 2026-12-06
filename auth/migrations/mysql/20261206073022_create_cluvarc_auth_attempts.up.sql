CREATE TABLE cluvarc_auth_attempts (
	key_hash VARCHAR(64) PRIMARY KEY,
	attempts INT NOT NULL,
	window_start BIGINT NOT NULL,
	INDEX cluvarc_auth_attempts_window (window_start)
);
