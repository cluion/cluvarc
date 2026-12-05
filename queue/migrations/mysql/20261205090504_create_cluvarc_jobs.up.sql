CREATE TABLE cluvarc_jobs (
	id BIGINT AUTO_INCREMENT PRIMARY KEY,
	job VARCHAR(255) NOT NULL,
	payload MEDIUMTEXT NOT NULL,
	status VARCHAR(16) NOT NULL,
	attempts INT NOT NULL,
	available_at BIGINT NOT NULL,
	reserved_until BIGINT NOT NULL,
	last_error TEXT NOT NULL,
	failed_at BIGINT NOT NULL,
	created_at BIGINT NOT NULL,
	INDEX cluvarc_jobs_claim (status, available_at)
);
