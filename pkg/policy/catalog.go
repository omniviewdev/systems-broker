package policy

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	pb "github.com/omniviewdev/systems-broker/api/policy/v1alpha1"
)

// Citation points to the upstream source that proves a catalog command only
// reads. Text is the exact cited line without leading white space, so a test
// can compare it with the pinned upstream file.
type Citation struct {
	Repository string
	Tag        string
	File       string
	Line       int
	Text       string
	Why        string
}

// URL returns a stable link to the cited line.
func (c *Citation) URL() string {
	return fmt.Sprintf("%s/blob/%s/%s#L%d", c.Repository, c.Tag, c.File, c.Line)
}

// RawURL returns the pinned raw file that contains the cited line.
func (c *Citation) RawURL() string {
	return fmt.Sprintf("https://raw.githubusercontent.com/%s/%s/%s",
		strings.TrimPrefix(c.Repository, "https://github.com/"), c.Tag, c.File)
}

// ArgSpec is one typed argument of a catalog command. Values are strings that
// must match Pattern; the engine serializes them.
type ArgSpec struct {
	Name    string
	Pattern string
}

// CatalogEntry is one read-only command the engine may send. Policies name
// entries; they never supply request bytes.
type CatalogEntry struct {
	Kind             pb.SourceKind
	Command          string
	Class            pb.DataClass
	Args             []ArgSpec
	MaxResponseBytes uint64
	// Daemons lists the daemon types that register the command.
	Daemons string
	// CheckedVersions lists upstream releases whose source was checked.
	CheckedVersions []string
	// Proof cites the registration and the handler of the command.
	Proof []Citation
	// Mask removes response members before mapping, whatever the grant.
	Mask *ResponseMask
}

// ResponseMask removes the members of one object whose keys match Secret.
type ResponseMask struct {
	Object string
	Secret func(key string) bool
}

const (
	cephRepository = "https://github.com/ceph/ceph"
	cephTag        = "v21.2.2"
	cephCommonCtx  = "src/common/ceph_context.cc"
	cephAdminSock  = "src/common/admin_socket.cc"
	cephOSD        = "src/osd/OSD.cc"
	cephSquid      = "v19.2.3"
	everyDaemon    = "every Ceph daemon"
)

// Catalog returns the engine's read-only command catalog. Every entry was
// checked against Ceph v21.2.2 and v19.2.3. Excluded on purpose, because they
// mutate, act or can write files: injectargs, config set and unset, perf reset,
// log flush, dump and reopen, bench, compact, heap, flush_journal, scrub, and
// the generic "output-file" argument, which makes any command write a file
// (src/common/admin_socket.cc:532). Every other command is absent.
func Catalog() []CatalogEntry {
	const (
		small  = 64 << 10
		medium = 1 << 20
		large  = 8 << 20
	)
	socket := pb.SourceKind_SOURCE_KIND_CEPH_ADMIN_SOCKET
	read, sensitive := pb.DataClass_DATA_CLASS_READ, pb.DataClass_DATA_CLASS_READ_SENSITIVE
	versions := []string{cephTag, cephSquid}
	name := ArgSpec{Pattern: `^[A-Za-z0-9_.:+-]{1,128}$`}
	logger, counter := name, name
	logger.Name, counter.Name = "logger", "counter"
	return []CatalogEntry{
		{
			Kind: socket, Command: "version", Class: read, MaxResponseBytes: small, Daemons: everyDaemon,
			CheckedVersions: versions, Proof: cephProof("version"),
		},
		{
			Kind: socket, Command: "status", Class: read, MaxResponseBytes: small, Daemons: "ceph-osd",
			CheckedVersions: versions, Proof: cephProof("status"),
		},
		{
			Kind: socket, Command: "perf dump", Class: read, Args: []ArgSpec{logger, counter}, MaxResponseBytes: large,
			Daemons: everyDaemon, CheckedVersions: versions, Proof: cephProof("perf dump"),
		},
		{
			Kind: socket, Command: "perf schema", Class: read, MaxResponseBytes: large, Daemons: everyDaemon,
			CheckedVersions: versions, Proof: cephProof("perf schema"),
		},
		{
			Kind: socket, Command: "dump_historic_ops", Class: sensitive, MaxResponseBytes: large, Daemons: "ceph-osd",
			CheckedVersions: versions, Proof: cephProof("dump_historic_ops"),
		},
		{
			Kind: socket, Command: "config diff", Class: sensitive, MaxResponseBytes: medium, Daemons: everyDaemon,
			CheckedVersions: versions, Proof: cephProof("config diff"),
			Mask: &ResponseMask{Object: ".diff", Secret: secretOptionName},
		},
	}
}

// cephProof cites, for one command, its registration and its handler at the
// pinned Ceph tag. The first citation always registers the command.
func cephProof(command string) []Citation {
	const registers = "registers the command"
	switch command {
	case "version":
		return cite(
			cephAdminSock+":1115", `register_command("version", version_hook.get(), "get ceph version");`, registers,
			cephAdminSock+":711", `if (command == "version") {`, "VersionHook dumps version, release and release_type")
	case "status":
		return cite(
			cephOSD+":4087",
			`int r = admin_socket->register_command("status", asok_hook,`,
			registers,
			cephOSD+":2841",
			`else if (prefix == "status") {`,
			"dumps superblock fields and changes nothing; it takes osd_lock, so a busy OSD answers late",
		)
	case "perf dump":
		return cite(
			cephCommonCtx+":781", `_admin_socket->register_command("perf dump name=logger,type=CephString,`+
				`req=false name=counter,type=CephString,req=false", _admin_hook, "dump non-labeled counters and their values");`,
			"registers the command with two optional string arguments",
			cephCommonCtx+":545", `command == "perf dump") {`,
			"calls dump_formatted on the counter collection and changes nothing")
	case "perf schema":
		return cite(
			cephCommonCtx+":785",
			`_admin_socket->register_command("perf schema", _admin_hook, "dump non-labeled counters schemas");`,
			registers,
			cephCommonCtx+":554",
			`command == "perf schema") {`,
			"calls dump_formatted with schema=true and changes nothing",
		)
	case "dump_historic_ops":
		return cite(
			cephOSD+":4114",
			`r = admin_socket->register_command("dump_historic_ops " \`,
			"registers the command; the optional filterstr argument is not in the catalog",
			cephOSD+":2898",
			`if (prefix == "dump_historic_ops") {`,
			"calls op_tracker.dump_historic_ops, which also drops history entries older than their age limit (OpHistory::cleanup), as the tracker does on its own; it changes no other state",
			"src/common/TrackedOp.cc:624",
			`f->dump_string("description", get_desc());`,
			"op descriptions carry object names, so the class is read_sensitive",
		)
	case "config diff":
		return cite(
			cephCommonCtx+":796", `"config diff", _admin_hook,`, registers,
			cephCommonCtx+":667", `} else if (command == "config diff") {`,
			`dumps _conf.diff inside a "diff" section and changes nothing`)
	}
	return nil
}

// cite builds citations from (file:line, exact text, reason) triples.
func cite(triples ...string) []Citation {
	const width = 3
	citations := make([]Citation, 0, len(triples)/width)
	for index := 0; index+width <= len(triples); index += width {
		file, line, _ := strings.Cut(triples[index], ":")
		number, _ := strconv.Atoi(line)
		citations = append(citations, Citation{
			Repository: cephRepository, Tag: cephTag, File: file, Line: number,
			Text: triples[index+1], Why: triples[index+2],
		})
	}
	return citations
}

// secretOptionName matches configuration option names that can hold secrets.
// Ceph has no secret flag on options, so names decide. "key" is the inline
// CephX key option.
func secretOptionName(name string) bool {
	lower := strings.ToLower(name)
	if lower == "key" || strings.HasSuffix(lower, "_key") || strings.HasSuffix(lower, "_keys") {
		return true
	}
	// URLs and URIs can embed user:password, as in dbstore_config_uri.
	for _, suffix := range []string{"_url", "_urls", "_uri", "_uris"} {
		if strings.HasSuffix(lower, suffix) {
			return true
		}
	}
	for _, word := range []string{"secret", "password", "passwd", "token", "credential"} {
		if strings.Contains(lower, word) {
			return true
		}
	}
	return false
}

// lookupCommand returns the catalog entry for a source kind and command.
func lookupCommand(kind pb.SourceKind, command string) (*CatalogEntry, []string) {
	var names []string
	entries := Catalog()
	for index := range entries {
		entry := &entries[index]
		if entry.Kind != kind {
			continue
		}
		if entry.Command == command {
			return entry, nil
		}
		names = append(names, entry.Command)
	}
	return nil, names
}

var errArgument = errors.New("argument")

// encodeCephRequest builds the admin socket request: one JSON object with the
// catalog prefix, "format":"json" and validated arguments, then a NUL byte.
// Ceph reads at most 1023 bytes before the terminator (admin_socket.cc:349).
func encodeCephRequest(entry *CatalogEntry, args map[string]string) ([]byte, error) {
	const maxRequestBytes = 1023
	object := map[string]string{"prefix": entry.Command, "format": "json"}
	for name, value := range args {
		index := slices.IndexFunc(entry.Args, func(spec ArgSpec) bool { return spec.Name == name })
		if index < 0 {
			return nil, fmt.Errorf("%w %q is not accepted by %q", errArgument, name, entry.Command)
		}
		if len(value) > MaxArgBytes || !regexp.MustCompile(entry.Args[index].Pattern).MatchString(value) {
			return nil, fmt.Errorf("%w %q must match %s", errArgument, name, entry.Args[index].Pattern)
		}
		object[name] = value
	}
	encoded, err := json.Marshal(object)
	if err != nil {
		return nil, fmt.Errorf("encode admin socket request: %w", err)
	}
	if len(encoded) > maxRequestBytes {
		return nil, fmt.Errorf("%w: the request exceeds the admin socket's %d bytes", errArgument, maxRequestBytes)
	}
	return append(encoded, 0), nil
}
