ALTER TABLE users ADD COLUMN password_hash VARCHAR(255) NOT NULL DEFAULT '';
CREATE UNIQUE INDEX users_email ON users (email);
