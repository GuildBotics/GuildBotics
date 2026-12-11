package store

// SchemaVersion is the schema version this build reads and writes. A store
// of any other version is refused instead of being misread. The Hub's
// automatic update reads this line of each commit, so it stays one line in
// this form.
const SchemaVersion = 59
