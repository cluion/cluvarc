-- Deleting a user deletes their orders.
CREATE TABLE orders (
	id BIGSERIAL PRIMARY KEY,
	user_id BIGINT NOT NULL REFERENCES users (id) ON DELETE CASCADE
);
CREATE INDEX orders_user_id ON orders (user_id);
