ALTER TABLE workers ADD COLUMN app_version TEXT
  CHECK (app_version IS NULL OR length(CAST(app_version AS BLOB)) <= 128);
