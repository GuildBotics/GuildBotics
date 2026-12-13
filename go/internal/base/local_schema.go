package base

// LocalRecordSchemaVersion is the generation of versioned workspace-local
// records. It starts above the shared schema at introduction so the previous
// Hub's check refuses migrated data before a rollback.
const LocalRecordSchemaVersion = 6
