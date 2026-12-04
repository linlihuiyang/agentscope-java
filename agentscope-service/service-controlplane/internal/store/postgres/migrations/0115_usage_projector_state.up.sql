ALTER TABLE usage_projector_state ADD COLUMN initialized BOOLEAN NOT NULL DEFAULT FALSE;
UPDATE usage_projector_state SET initialized = last_event_id > 0;
