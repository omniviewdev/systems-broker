// Package homebrewexec implements explicitly enrolled native Homebrew operations.
// It is separate from command-free installed-package observation.
package homebrewexec

import (
	"io"
	"time"
)

// GitTrustPolicy selects the operator-owned authority for native Git helper ancestors.
// Neither policy grants privilege or contains native code effects.
type GitTrustPolicy string

const (
	GitTrustStrict      GitTrustPolicy = "strict-v1"
	GitTrustDarwinAdmin GitTrustPolicy = "darwin-admin-git-v1"
)

// Config is operator policy; callers cannot supply these paths through requests.
// Private execution directories reduce ambient configuration, not native code effects.
type Config struct {
	Prefix    string `json:"Prefix"`
	Home      string `json:"Home"`
	Cache     string `json:"Cache"`
	Logs      string `json:"Logs"`
	Temporary string `json:"Temporary"`
	// ExpectedCodeDigest is the lowercase SHA-256 of this installation's manifest.
	// Empty explicitly enrolls reviewed current code, not authenticity or release support.
	ExpectedCodeDigest   string         `json:"ExpectedCodeDigest"`
	AllowQueries         bool           `json:"AllowQueries"`
	AllowFormulaUpgrades bool           `json:"AllowFormulaUpgrades"`
	GitTrustPolicy       GitTrustPolicy `json:"GitTrustPolicy"`
}

// FileIdentity is descriptor-checked Darwin kernel evidence, not a path-derived identity.
// Known distinguishes absent evidence from valid zero-valued kernel fields.
// Mode contains native POSIX type and permission bits; it is not an ACL assertion.
type FileIdentity struct {
	Known        bool   `json:"Known"`
	Device       uint64 `json:"Device"`
	Inode        uint64 `json:"Inode"`
	Generation   uint32 `json:"Generation"`
	UID          uint32 `json:"UID"`
	GID          uint32 `json:"GID"`
	Mode         uint32 `json:"Mode"`
	Flags        uint32 `json:"Flags"`
	BirthSeconds int64  `json:"BirthSeconds"`
	BirthNanos   int64  `json:"BirthNanos"`
}

// GitIdentity is bounded evidence for the Git selected by the reviewed Homebrew bootstrap.
// Known is false for execution-free inspection; a reported version is bound to actual native code.
type GitIdentity struct {
	Known              bool           `json:"Known"`
	Executable         string         `json:"Executable"`
	ResolvedExecutable string         `json:"ResolvedExecutable"`
	Version            string         `json:"Version"`
	CodeDigest         string         `json:"CodeDigest"`
	SelectionDigest    string         `json:"SelectionDigest"`
	TrustPolicy        GitTrustPolicy `json:"TrustPolicy"`
	AuthorityDigest    string         `json:"AuthorityDigest"`
	Object             FileIdentity   `json:"Object"`
}

// Identity binds a native prefix and explicitly enrolled executable-code profile.
// Release stays empty unless a structured current release source is established.
// The profile identifies reviewed entry protocols, not a signature or a supported release range.
type Identity struct {
	ProviderID     string `json:"ProviderID"`
	Prefix         string `json:"Prefix"`
	Repository     string `json:"Repository"`
	Executable     string `json:"Executable"`
	UserConfigHome string `json:"UserConfigHome"`
	Profile        string `json:"Profile"`
	CodeDigest     string `json:"CodeDigest"`
	// ReviewDigest fingerprints the bounded provider core; empty means that projection exceeded its bound.
	// Only an independently recognized reviewed digest establishes command/control compatibility.
	ReviewDigest      string       `json:"ReviewDigest"`
	ConfigDigest      string       `json:"ConfigDigest"`
	Release           string       `json:"Release"`
	CredentialsKnown  bool         `json:"CredentialsKnown"`
	ControlsReviewed  bool         `json:"ControlsReviewed"`
	UID               uint32       `json:"UID"`
	GID               uint32       `json:"GID"`
	PrefixObject      FileIdentity `json:"PrefixObject"`
	RepositoryObject  FileIdentity `json:"RepositoryObject"`
	ExecutableObject  FileIdentity `json:"ExecutableObject"`
	ManifestEntries   uint32       `json:"ManifestEntries"`
	ManifestBytes     uint64       `json:"ManifestBytes"`
	RequiresModernGit bool         `json:"RequiresModernGit"`
	Git               GitIdentity  `json:"Git"`
}

// Entry preserves native installed and outdated evidence without version guessing.
// Only native outdated records supply CurrentVersion; an empty value is unknown.
// PinnedKnown and HeadKnown distinguish missing safety evidence from a native false value.
type Entry struct {
	Name              string
	FullName          string
	Kind              string
	CurrentVersion    string
	DefinitionDigest  string
	IneligibleReason  string
	InstalledVersions []string
	Pinned            bool
	PinnedKnown       bool
	Head              bool
	HeadKnown         bool
	Outdated          bool
	UpgradeEligible   bool
}

// Snapshot is one bounded, non-atomic sequence of native structured queries.
type Snapshot struct {
	Identity Identity
	Entries  []Entry
	Start    time.Time
	End      time.Time
}

// Selection is an exact native formula target, not a caller command or catalog match.
type Selection struct {
	Identity          Identity
	Name              string
	FullName          string
	Kind              string
	CurrentVersion    string
	DefinitionDigest  string
	InstalledVersions []string
}

// ExecutionResult distinguishes native launch, completion and output evidence.
// Successful exit does not establish verification or application health.
type ExecutionResult struct {
	Started        bool
	Exited         bool
	ExitCode       int
	Signal         string
	OutputBytes    uint64
	StdoutBytes    uint64
	StderrBytes    uint64
	DiscardedBytes uint64
	// StreamsDrained records native wait and both pipe EOFs, independently of diagnostic delivery.
	StreamsDrained bool
	OutputComplete bool
}

// Output receives already bounded owner diagnostics. It must not block native drainage.
type Output struct {
	Stdout io.Writer
	Stderr io.Writer
	// OnStarted records real native submission after start, with output drainers already active.
	// A journal error must not stop drainage or kill a submitted native write.
	OnStarted func(pid int) error
}

// Engine is immutable after enrollment; one native call owns its gate at a time.
type Engine struct {
	config   Config
	identity Identity
	gate     chan struct{}
}
