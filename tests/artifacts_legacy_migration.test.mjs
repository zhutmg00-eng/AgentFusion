import './_helpers/env.mjs';
import { test } from 'node:test';
import assert from 'node:assert/strict';
import path from 'node:path';
import { DatabaseSync } from 'node:sqlite';
import { TEST_DB_DIR } from './_helpers/env.mjs';
import { Store } from '../src/store.js';

test('an existing artifact survives the availability migration and a second startup', () => {
  const db = path.join(TEST_DB_DIR, 'legacy_artifact_migration.db');
  const old = new DatabaseSync(db);
  old.exec(
    "CREATE TABLE artifacts(artifact_id TEXT PRIMARY KEY, project_id TEXT, session_id TEXT NOT NULL, file_id TEXT NOT NULL, path TEXT NOT NULL, title TEXT NOT NULL, type TEXT, status TEXT NOT NULL DEFAULT 'active', source TEXT, description TEXT, current_version INTEGER NOT NULL DEFAULT 1, version_count INTEGER NOT NULL DEFAULT 1, created_at TEXT NOT NULL, updated_at TEXT NOT NULL, last_delivered_at TEXT NOT NULL);" +
    "INSERT INTO artifacts(artifact_id,project_id,session_id,file_id,path,title,created_at,updated_at,last_delivered_at) VALUES('retained','project','session','f1','s.md','保留','t','t','t')"
  );
  old.close();
  for (let i = 0; i < 2; i++) {
    const store = new Store(db);
    try {
      const row = store.db.prepare("SELECT title, availability_state FROM artifacts WHERE artifact_id='retained'").get();
      assert.equal(row.title, '保留');
      assert.equal(row.availability_state, 'unknown');
      assert.equal(store.db.prepare("SELECT count(*) n FROM pragma_index_info('idx_artifacts_home') WHERE name='availability_state'").get().n, 1);
      assert.equal(store.db.prepare('PRAGMA integrity_check').get().integrity_check,'ok');
    } finally { store.close(); }
  }
});
