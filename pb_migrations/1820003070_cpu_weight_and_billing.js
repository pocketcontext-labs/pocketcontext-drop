// Track awake VMM-committed memory on nodes for peak-based RAM admission and
// bill private_tiered 1x-8x apps by tier units instead of integral vcpu.
migrate((app) => {
  const run = sql => app.db().newQuery(sql).execute();

  run("ALTER TABLE drop_node_memory ADD COLUMN committed_mib INTEGER NOT NULL DEFAULT 0");

  run("DROP TRIGGER IF EXISTS drop_credit_execution_create");
  run("DROP TRIGGER IF EXISTS drop_credit_execution_update");
  for (const event of ["INSERT", "UPDATE OF deployment_seq,current_release"]) {
    const trigger = event === "INSERT" ? "drop_credit_execution_create" : "drop_credit_execution_update";
    run(`CREATE TRIGGER ${trigger} AFTER ${event} ON apps WHEN NEW.current_release<>'' BEGIN
      INSERT OR IGNORE INTO drop_credit_executions(app,deployment,units)
      VALUES(NEW.id,NEW.nib_app_id||'-dep-'||CAST(NEW.deployment_seq AS INTEGER),
        CASE WHEN NEW.beta_digest<>'' OR NEW.private_tiered=1 THEN max(1,CAST(NEW.memory_mib/256 AS INTEGER)) ELSE NEW.vcpu END);
      END`);
  }
}, (app) => {
  const run = sql => app.db().newQuery(sql).execute();

  run("DROP TRIGGER IF EXISTS drop_credit_execution_create");
  run("DROP TRIGGER IF EXISTS drop_credit_execution_update");
  for (const event of ["INSERT", "UPDATE OF deployment_seq,current_release"]) {
    const trigger = event === "INSERT" ? "drop_credit_execution_create" : "drop_credit_execution_update";
    run(`CREATE TRIGGER ${trigger} AFTER ${event} ON apps WHEN NEW.current_release<>'' BEGIN
      INSERT OR IGNORE INTO drop_credit_executions(app,deployment,units)
      VALUES(NEW.id,NEW.nib_app_id||'-dep-'||CAST(NEW.deployment_seq AS INTEGER),
        CASE WHEN NEW.beta_digest<>'' THEN max(1,CAST(NEW.memory_mib/256 AS INTEGER)) ELSE NEW.vcpu END);
      END`);
  }
  run("ALTER TABLE drop_node_memory DROP COLUMN committed_mib");
});
