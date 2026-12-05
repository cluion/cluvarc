CREATE TABLE cluvarc_sessions (
	id VARCHAR(64) PRIMARY KEY,
	user_id VARCHAR(255) NOT NULL,
	created_at BIGINT NOT NULL,
	last_seen_at BIGINT NOT NULL,
	INDEX cluvarc_sessions_user (user_id)
);
CREATE TABLE cluvarc_tokens (
	id BIGINT AUTO_INCREMENT PRIMARY KEY,
	user_id VARCHAR(255) NOT NULL,
	name VARCHAR(100) NOT NULL,
	hash VARCHAR(64) NOT NULL UNIQUE,
	created_at BIGINT NOT NULL,
	last_used_at BIGINT NOT NULL,
	expires_at BIGINT NOT NULL,
	INDEX cluvarc_tokens_user (user_id)
);
