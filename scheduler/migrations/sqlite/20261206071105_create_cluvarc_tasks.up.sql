CREATE TABLE cluvarc_tasks (
	name TEXT PRIMARY KEY,
	last_due INTEGER NOT NULL,
	lease_until INTEGER NOT NULL
);
