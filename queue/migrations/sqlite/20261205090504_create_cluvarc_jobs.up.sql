CREATE TABLE cluvarc_jobs (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	job TEXT NOT NULL,
	payload TEXT NOT NULL,
	status TEXT NOT NULL,
	attempts INTEGER NOT NULL,
	available_at INTEGER NOT NULL,
	reserved_until INTEGER NOT NULL,
	last_error TEXT NOT NULL,
	failed_at INTEGER NOT NULL,
	created_at INTEGER NOT NULL
);
CREATE INDEX cluvarc_jobs_claim ON cluvarc_jobs (status, available_at);
