CREATE TABLE cluvarc_tasks (
	name VARCHAR(255) PRIMARY KEY,
	last_due BIGINT NOT NULL,
	lease_until BIGINT NOT NULL
);
