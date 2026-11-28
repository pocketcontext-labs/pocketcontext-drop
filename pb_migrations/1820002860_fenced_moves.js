// Fenced moves (docs/hosting.md#moves): while an app moves, placements.node
// stays the source and moving_to names the target. move_seq numbers the
// placement's move attempts (never reused, so a stale fence never matches);
// move_deadline is when the control plane aborts a move without the source's
// fence. Hidden: only Drop's Go code and admin operations read them, never a
// node or the records API.
migrate((app) => {
  const placements = app.findCollectionByNameOrId("placements");
  const nodes = app.findCollectionByNameOrId("nodes");
  placements.fields.add(new RelationField({name: "moving_to", collectionId: nodes.id, maxSelect: 1, cascadeDelete: false, hidden: true}));
  placements.fields.add(new NumberField({name: "move_seq", min: 0, onlyInt: true, hidden: true}));
  placements.fields.add(new DateField({name: "move_deadline", hidden: true}));
  placements.indexes.push("CREATE INDEX idx_placements_moving_to ON placements (moving_to)");
  app.save(placements);
}, () => { throw new Error("Restore the pre-upgrade backup."); });
