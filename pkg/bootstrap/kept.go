package bootstrap

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// KeptOutcome is what a start did about a kept copy of the broker.
type KeptOutcome string

const (
	// KeptUnknown means the node gave no answer (a Windows node, or a script that
	// did not say).
	KeptUnknown KeptOutcome = ""
	// KeptOff means KeepOptions.Enabled is false. The node's copy that is still
	// there is reported in KeptResult.
	KeptOff KeptOutcome = "off"
	// KeptReused means a kept copy passed every check, and nothing was uploaded.
	KeptReused KeptOutcome = "reused"
	// KeptStored means the broker was uploaded and kept.
	KeptStored KeptOutcome = "stored"
	// KeptNotStored means the broker was uploaded and runs from its session
	// directory; KeptResult.Reason says why it was not kept.
	KeptNotStored KeptOutcome = "not_stored"
)

// KeptReason says why a copy was not kept.
type KeptReason string

const (
	KeptNoSpace  KeptReason = "no_space"  // the home's file system has no room for it
	KeptNoHome   KeptReason = "no_home"   // HOME is unset, relative or the root
	KeptUnsafe   KeptReason = "unsafe"    // the directory or a parent is not private to the account
	KeptPlatform KeptReason = "platform"  // only Linux nodes keep a copy
	KeptWrite    KeptReason = "write"     // the home cannot be written
	KeptNoRef    KeptReason = "reference" // this computer has no installation reference
)

// KeptResult is the start's own report: no extra round trip. After a start
// the node's own listing says ThisVersion and OtherVersions; the names in it
// are the node's claim, and only a reuse verifies a copy.
type KeptResult struct {
	Outcome KeptOutcome
	// Reason is set with KeptNotStored.
	Reason KeptReason
	// Replaced says that a copy of this version was found, failed a check, was
	// removed and was uploaded again.
	Replaced bool
	// TooManyRefs says that the directory holds over 1000 references: none was
	// judged or expired and no copy was removed in this start.
	TooManyRefs bool
	// ThisVersion: the kept directory holds a file named for this version.
	ThisVersion bool
	// OtherVersions counts files named for other versions that remain, because
	// another reference still names them.
	OtherVersions int
}

const (
	shaLength     = 64
	sizeDigits    = 12
	countDigits   = 4
	leftDigits    = 6
	maxKeptCopies = 64
)

//nolint:gochecknoglobals // Immutable code-to-reason table, read only by parseKept.
var keptReasons = map[string]KeptReason{
	codeNoSpace: KeptNoSpace,
	"NOHOME":    KeptNoHome,
	codeUnsafe:  KeptUnsafe,
	"PLATFORM":  KeptPlatform,
	codeWrite:   KeptWrite,
}

// parseKept reads "SB1 KEPT <token> <outcome> <reason|-> <0|1> <others>".
func parseKept(line, token string) (KeptResult, bool) {
	rest, found := strings.CutPrefix(line, "SB1 KEPT "+token+" ")
	if !found {
		return KeptResult{}, false
	}
	fields := strings.Split(rest, " ")
	if len(fields) != 4 || (fields[2] != "0" && fields[2] != "1") || len(fields[3]) == 0 || len(fields[3]) > 3 {
		return KeptResult{}, false
	}
	others, err := strconv.Atoi(fields[3])
	if err != nil || others < 0 {
		return KeptResult{}, false
	}
	result := KeptResult{ThisVersion: fields[2] == "1", OtherVersions: others}
	switch fields[0] {
	case "off":
		result.Outcome = KeptOff
	case "reused":
		result.Outcome = KeptReused
	case "stored":
		result.Outcome = KeptStored
	case "notstored":
		result.Outcome = KeptNotStored
	default:
		return KeptResult{}, false
	}
	switch reason := fields[1]; {
	case reason == "-":
	case reason == "BADCOPY" && (result.Outcome == KeptStored || result.Outcome == KeptReused):
		result.Replaced = true
	case reason == "MANYREFS" && (result.Outcome == KeptStored || result.Outcome == KeptReused):
		result.TooManyRefs = true
	case result.Outcome == KeptNotStored:
		kind, known := keptReasons[reason]
		if !known {
			return KeptResult{}, false
		}
		result.Reason = kind
	default:
		return KeptResult{}, false
	}
	if result.Outcome == KeptNotStored && result.Reason == "" {
		return KeptResult{}, false
	}
	return result, true
}

// KeptDirState is what the node's kept directory is.
type KeptDirState string

const (
	// KeptDirOK means the directory is there, private to the account, with its marker.
	KeptDirOK KeptDirState = "ok"
	// KeptDirAbsent means there is no directory.
	KeptDirAbsent KeptDirState = "absent"
	// KeptDirUnsafe means a directory, a parent or the home is not private to the
	// account, is a symlink, or carries no marker of ours; nothing was touched.
	KeptDirUnsafe KeptDirState = "unsafe"
	// KeptDirNoHome means the account's home cannot hold it.
	KeptDirNoHome KeptDirState = "no_home"
	// KeptDirPlatform means only Linux nodes keep a copy.
	KeptDirPlatform KeptDirState = "platform"
	// KeptDirNoSpace means the directory could not be written, for lack of space.
	KeptDirNoSpace KeptDirState = "no_space"
	// KeptDirWrite means the directory could not be written, and not for lack of space.
	KeptDirWrite KeptDirState = "write"
)

// KeptCopy is a file of the kept directory named for a version.
type KeptCopy struct {
	SHA256 string
	Size   int64
}

// KeptListing is the node's account of its kept directory. Everything in it
// is the node's claim: a copy is verified only when a start reuses it.
type KeptListing struct {
	Dir KeptDirState
	// Copies are the regular files named bin-<sha256>, at most 64.
	Copies []KeptCopy
	// References counts the live references of every program and computer.
	References int
	// Mine is the version that this installation's reference names, or "".
	Mine string
}

// KeptScope says how much RemoveKept removes.
type KeptScope string

const (
	// KeptScopeOwn removes this installation's reference, and every copy that
	// no live reference then names.
	KeptScopeOwn KeptScope = "own"
	// KeptScopeAll removes the whole directory, other programs' and computers'
	// references and copies included, after the same checks of owner, mode and
	// marker. They upload again at their next start.
	KeptScopeAll KeptScope = "all"
)

// KeptQuery names the installation that asks. Reference is required for
// KeptScopeOwn and optional for a check, where it finds Mine.
type KeptQuery struct {
	Reference string
	// Now is the client's time for the expiry of references; zero is the clock.
	Now time.Time
}

// KeptRemoval is the node's report of a removal.
type KeptRemoval struct {
	Dir KeptDirState
	// CopiesRemoved counts the copies that were removed.
	CopiesRemoved int
	// OwnReference says that this installation had a reference there.
	OwnReference bool
	// Left counts the entries that a removal of everything could not remove.
	Left int
}

// CheckKept lists the node's kept directory over one exec session of
// transport. It changes nothing on the node.
func CheckKept(ctx context.Context, transport ExecTransport, query KeptQuery) (*KeptListing, error) {
	lines, err := runKept(ctx, transport, posixKeptCheckBody, "", query)
	if err != nil {
		return nil, err
	}
	listing := &KeptListing{}
	for _, line := range lines[:len(lines)-1] {
		if !listing.take(strings.Split(line, " ")) {
			return nil, errUnexpectedStatus
		}
	}
	if listing.Dir == "" {
		return nil, errUnexpectedStatus
	}
	return listing, nil
}

// RemoveKept removes kept copies on the node over one exec session of
// transport. It never follows a symlink and refuses a directory that fails
// the owner, mode and marker checks. Stop a broker of this program on the node
// first: a running broker has its own private copy, but the caller owns that
// order.
func RemoveKept(ctx context.Context, transport ExecTransport, scope KeptScope, query KeptQuery) (*KeptRemoval, error) {
	if scope != KeptScopeOwn && scope != KeptScopeAll {
		return nil, fmt.Errorf("bootstrap: unknown scope %q", scope)
	}
	if scope == KeptScopeOwn && !validReference(query.Reference) {
		return nil, errors.New("bootstrap: removing own copies needs the installation reference")
	}
	lines, err := runKept(ctx, transport, posixKeptRemoveBody, string(scope), query)
	if err != nil {
		return nil, err
	}
	removal := &KeptRemoval{}
	for _, line := range lines[:len(lines)-1] {
		if !removal.take(strings.Split(line, " ")) {
			return nil, errUnexpectedStatus
		}
	}
	if removal.Dir == "" {
		return nil, errUnexpectedStatus
	}
	return removal, nil
}

// take reads one SB1K line of a check; false for any line that does not fit.
func (l *KeptListing) take(fields []string) bool {
	switch {
	case len(fields) == 3 && fields[1] == "DIR":
		state, ok := keptDirState(fields[2])
		if !ok || l.Dir != "" {
			return false
		}
		l.Dir = state
	case len(fields) == 4 && fields[1] == "BIN":
		size, ok := decimal(fields[3], sizeDigits)
		if !ok || !validSHA(fields[2]) || len(l.Copies) >= maxKeptCopies {
			return false
		}
		l.Copies = append(l.Copies, KeptCopy{SHA256: fields[2], Size: size})
	case len(fields) == 3 && fields[1] == "REFS":
		count, ok := decimal(fields[2], countDigits)
		if !ok {
			return false
		}
		l.References = int(count)
	case len(fields) == 3 && fields[1] == "MINE":
		if fields[2] != "-" {
			if !validSHA(fields[2]) {
				return false
			}
			l.Mine = fields[2]
		}
	default:
		return false
	}
	return true
}

// take reads one SB1K line of a removal; false for any line that does not fit.
func (r *KeptRemoval) take(fields []string) bool {
	switch {
	case len(fields) == 3 && fields[1] == "DIR":
		state, ok := keptDirState(fields[2])
		if !ok || r.Dir != "" {
			return false
		}
		r.Dir = state
	case len(fields) == 3 && fields[1] == "OWN" && (fields[2] == "yes" || fields[2] == "no"):
		r.OwnReference = fields[2] == "yes"
	case len(fields) == 3 && fields[1] == "LEFT":
		count, ok := decimal(fields[2], leftDigits)
		if !ok {
			return false
		}
		r.Left = int(count)
	case len(fields) == 3 && fields[1] == "DONE":
		count, ok := decimal(fields[2], countDigits)
		if !ok {
			return false
		}
		r.CopiesRemoved = int(count)
		if r.Dir == "" {
			r.Dir = KeptDirOK
		}
	default:
		return false
	}
	return true
}

func keptDirState(word string) (KeptDirState, bool) {
	switch word {
	case "OK":
		return KeptDirOK, true
	case "ABSENT":
		return KeptDirAbsent, true
	case codeUnsafe:
		return KeptDirUnsafe, true
	case "NOHOME":
		return KeptDirNoHome, true
	case "PLATFORM":
		return KeptDirPlatform, true
	case codeNoSpace:
		return KeptDirNoSpace, true
	case codeWrite:
		return KeptDirWrite, true
	default:
		return "", false
	}
}

func validSHA(text string) bool {
	if len(text) != shaLength {
		return false
	}
	for _, r := range text {
		if r < '0' || r > '9' && r < 'a' || r > 'f' {
			return false
		}
	}
	return true
}

// decimal reads up to digits decimal digits.
func decimal(text string, digits int) (int64, bool) {
	if text == "" || len(text) > digits {
		return 0, false
	}
	for _, r := range text {
		if r < '0' || r > '9' {
			return 0, false
		}
	}
	value, err := strconv.ParseInt(text, 10, 64)
	return value, err == nil
}

// runKept runs one of the kept scripts and returns its SB1K lines up to and
// including the END line. Anything else on the node's stdout is an error.
func runKept(ctx context.Context, transport ExecTransport, body, scope string, query KeptQuery) ([]string, error) {
	if query.Reference != "" && !validReference(query.Reference) {
		return nil, errors.New("bootstrap: the installation reference needs 32 lower-case hexadecimal digits")
	}
	var nonce [32]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return nil, err
	}
	now := query.Now
	if now.IsZero() {
		now = time.Now()
	}
	assign := func(key, value string) string { return key + "=" + shellQuote(value) + "\n" }
	assignments := assign("token", hex.EncodeToString(nonce[:])) + assign("keep_ref", query.Reference) +
		assign("client_now", strconv.FormatInt(now.Unix(), 10)) + assign("scope", scope) + assign("digest", "")
	stderr := newBoundedBuffer(stderrLimit)
	output, err := runCommandInput(ctx, transport, posixCommand(posixKeptScript(assignments, body)), nil, stderr)
	if err != nil {
		return nil, fmt.Errorf("bootstrap: kept directory: %w", err)
	}
	var lines []string
	for line := range strings.Lines(output) {
		line = strings.TrimSuffix(line, "\n")
		if !strings.HasPrefix(line, "SB1K ") || len(line) > statusLineLimit {
			return nil, errUnexpectedStatus
		}
		lines = append(lines, line)
	}
	if len(lines) == 0 || lines[len(lines)-1] != "SB1K END" {
		return nil, errUnexpectedStatus
	}
	return lines, nil
}
