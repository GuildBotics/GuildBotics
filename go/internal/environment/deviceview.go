package environment

// DeviceView is the device's preflight as the screens and the CLI show it.
type DeviceView struct {
	// Platform is the device's operating system: macos, linux or windows.
	Platform  string         `json:"platform"`
	Runtime   RuntimeView    `json:"runtime"`
	Resources *ResourcesView `json:"resources"`
	Snapshot  SnapshotView   `json:"snapshot"`
	Image     ImageView      `json:"image"`
	// Network is the declared network, null when it cannot be read.
	Network *DeclaredNetwork `json:"network"`
	DNS     DNSView          `json:"dns"`
	// Problem is why no command can start here, "" when one can, and
	// ProblemSetting the setting that has to change: runtime, declaration,
	// image, snapshot, building or filesystem.
	Problem        string     `json:"problem"`
	ProblemSetting string     `json:"problem_setting"`
	Warning        string     `json:"warning"`
	Access         GrantsView `json:"access"`
}

// RuntimeView is whether the microVM runtime can run here.
type RuntimeView struct {
	Available bool   `json:"available"`
	Reason    string `json:"reason"`
	Version   string `json:"version"`
	Home      string `json:"home"`
}

// ResourcesView are what each microVM boots with.
type ResourcesView struct {
	MemoryMiB uint32 `json:"memory_mib"`
	CPUs      uint8  `json:"cpus"`
}

// SnapshotView is the workspace's snapshot for the declaration.
type SnapshotView struct {
	// State is ready, missing, stale, building or failed.
	State  string `json:"state"`
	Name   string `json:"name"`
	Path   string `json:"path"`
	Detail string `json:"detail"`
	// NextRetryAt is when a failed build is tried again, in Unix
	// milliseconds.
	NextRetryAt *uint64  `json:"next_retry_at"`
	BuildDue    bool     `json:"build_due"`
	Output      []string `json:"output"`
}

// ImageView is the base image the declaration names and what the runtime
// holds of it.
type ImageView struct {
	Default      string            `json:"default"`
	Architecture string            `json:"architecture"`
	Reference    string            `json:"reference"`
	Digest       string            `json:"digest"`
	Digests      map[string]string `json:"digests"`
	Present      bool              `json:"present"`
	Held         string            `json:"held"`
	Problem      string            `json:"problem"`
	Warning      string            `json:"warning"`
	LoadCommand  string            `json:"load_command"`
}

// DeclaredNetwork is the network the workspace declares, as NetworkView
// shows it.
type DeclaredNetwork struct {
	Mode              Mode     `json:"mode"`
	AllowedDomains    []string `json:"allowed_domains"`
	AllowLocalNetwork bool     `json:"allow_local_network"`
}

// DNSView is the declared DNS and the nameservers it names here, as
// NetworkView shows it.
type DNSView struct {
	// Declared is "host", or the nameservers named.
	Declared    string   `json:"declared"`
	Nameservers []string `json:"nameservers"`
	Problem     string   `json:"problem"`
}
