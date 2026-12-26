ALTER TABLE shopping_pickups
  ADD COLUMN IF NOT EXISTS user_id UUID REFERENCES users(id);

CREATE INDEX IF NOT EXISTS idx_shopping_pickups_user_id ON shopping_pickups(user_id);
