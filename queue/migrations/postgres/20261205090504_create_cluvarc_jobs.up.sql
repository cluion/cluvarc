CREATE TABLE cluvarc_jobs (
	id BIGSERIAL PRIMARY KEY,
	job VARCHAR(255) NOT NULL,
	payload TEXT NOT NULL,
	status VARCHAR(16) NOT NULL,
	attempts INTEGER NOT NULL,
	available_at BIGINT NOT NULL,
	reserved_until BIGINT NOT NULL,
	last_error TEXT NOT NULL,
	failed_at BIGINT NOT NULL,
	created_at BIGINT NOT NULL
);
CREATE INDEX cluvarc_jobs_claim ON cluvarc_jobs (status, available_at);
