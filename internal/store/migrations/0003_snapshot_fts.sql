CREATE VIRTUAL TABLE snapshots_fts USING fts5(text, content='snapshots', content_rowid='id', tokenize='trigram');

CREATE TRIGGER snapshots_fts_insert AFTER INSERT ON snapshots BEGIN
  INSERT INTO snapshots_fts(rowid, text) VALUES(new.id, new.text);
END;

CREATE TRIGGER snapshots_fts_delete AFTER DELETE ON snapshots BEGIN
  INSERT INTO snapshots_fts(snapshots_fts, rowid, text) VALUES('delete', old.id, old.text);
END;

-- snapshots 目前没有 UPDATE，以后加 UPDATE 时要补 AFTER UPDATE 触发器。
INSERT INTO snapshots_fts(snapshots_fts) VALUES('rebuild');
