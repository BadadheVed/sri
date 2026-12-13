package store

// Full is everything the product backend needs from persistence: the existing
// incident write path plus the interfaces added for the UI. Store itself is
// unchanged so existing fakes and callers keep compiling.
type Full interface {
	Store
	AuthStore
	ClusterStore
	SettingsStore
	IncidentReader
	ApprovalStore
}

var (
	_ Full = (*PostgresStore)(nil)
	_ Full = (*MemoryStore)(nil)
)
