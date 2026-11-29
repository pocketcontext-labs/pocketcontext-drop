// Review state stays separate from signed-off customer debits.
migrate(app => {
  app.db().newQuery(`CREATE TABLE drop_export_exceptions (
    bucket TEXT NOT NULL,day TEXT NOT NULL,app TEXT NOT NULL,reason TEXT NOT NULL,
    lens_revision INTEGER NOT NULL,cur_revision INTEGER NOT NULL,shortfall_microcredits INTEGER,
    PRIMARY KEY(bucket,day,app,reason)
  )`).execute();
}, () => { throw new Error("Restore a backup to roll back export review state."); });
