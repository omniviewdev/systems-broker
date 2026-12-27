// Package client exposes the broker API without an Omniview dependency.
package client

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf16"

	"google.golang.org/protobuf/proto"

	policyv1alpha1 "github.com/omniviewdev/systems-broker/api/policy/v1alpha1"
	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/nativelog"
	"github.com/omniviewdev/systems-broker/internal/protocol"
	"github.com/omniviewdev/systems-broker/pkg/bootstrap"
	"github.com/omniviewdev/systems-broker/pkg/filesystem"
	"github.com/omniviewdev/systems-broker/pkg/packagecontrol"
	collectionpolicy "github.com/omniviewdev/systems-broker/pkg/policy"
	"github.com/omniviewdev/systems-broker/pkg/servicecontrol"
)

// ErrCapabilityDeclarationUnsupported reports that the peer cannot declare operation capabilities.
var ErrCapabilityDeclarationUnsupported = errors.New("peer does not declare operation capabilities")

// Options controls wire resource limits and heartbeat policy.
type Options = protocol.Options

// Error is a structured server or protocol status.
type Error = protocol.Error

const unknownOperationMessage = "unknown operation"

// classifyResponseError exposes peer wire violations as a structured SDK status
// while retaining the original protocol cause for [errors.As] and [errors.Is].
// Remote operation statuses, transport loss, and cancellation stay unchanged.
func classifyResponseError(err error) error {
	if err == nil {
		return nil
	}
	if _, malformed := errors.AsType[*protocol.FrameError](err); !malformed {
		return err
	}
	return fmt.Errorf("%w: %w", &Error{
		Code: v1.Code_INCOMPATIBLE_VERSION, Message: "invalid broker protocol response",
	}, err)
}

type Client struct {
	wire                *protocol.Client
	localLogProcess     *processStream
	observationEpoch    string
	observationRevision atomic.Uint64
}
type Subscription struct{ stream *protocol.Stream }

// Dial takes ownership of stream, including on negotiation failure.
func Dial(ctx context.Context, stream io.ReadWriteCloser, options Options) (*Client, error) {
	wire, err := protocol.Dial(ctx, stream, options)
	if err != nil {
		_ = stream.Close()
		return nil, err
	}
	return &Client{wire: wire, observationEpoch: rand.Text()}, nil
}
func (c *Client) Call(ctx context.Context, q *v1.Request) (*v1.Batch, error) {
	if q.GetOperation() == v1.Operation_OPERATION_PACKAGE_MANAGEMENT || q.GetPackageManagement() != nil {
		return nil, invalidPackageManagementRequest("package management requires PackageManagement")
	}
	if q.GetOperation() == v1.Operation_OPERATION_FILESYSTEM_OBSERVE || q.GetFilesystemObserve() != nil {
		return nil, invalidFilesystemRequest("filesystem observations require FilesystemObserve")
	}
	if q.GetOperation() == v1.Operation_OPERATION_PROCESS_DETAIL || q.GetProcessDetail() != nil {
		return nil, invalidProcessDetailRequest("process detail requires ProcessDetail")
	}
	if q.GetOperation() == v1.Operation_OPERATION_PROCESS_INVENTORY || q.GetProcessInventory() != nil {
		return nil, invalidProcessInventoryRequest("process inventory requires ProcessInventory")
	}
	if q.GetOperation() == v1.Operation_OPERATION_PROCESS_ICONS || q.GetProcessIcons() != nil {
		return nil, invalidProcessIconsRequest("process icons require ProcessIcons")
	}
	if q.GetOperation() == v1.Operation_OPERATION_SERVICE_PROCESSES || q.GetServiceProcesses() != nil {
		return nil, invalidServiceProcessesRequest("service processes require ServiceProcesses")
	}
	if q.GetOperation() == v1.Operation_OPERATION_LOGS || nativelog.HasRequest(q) {
		return nil, invalidLogRequest("native logs require LogSources or LogSubscribe")
	}
	if q.GetOperation() == v1.Operation_OPERATION_COLLECTION_POLICY || q.GetCollectionPolicy() != nil {
		return nil, invalidPolicyRequest(
			"collection policies require LoadPolicy, UnloadPolicy, ValidatePolicy or ListPolicies",
		)
	}
	batch, err := c.wire.Call(ctx, q)
	if err == nil && batch.GetFilesystemObservation() != nil {
		return nil, invalidFilesystemResult("filesystem observation received outside its dedicated stream")
	}
	if err == nil && batch.GetPackageManagement() != nil {
		return nil, invalidPackageManagementResult("package management received outside its dedicated method")
	}
	return batch, classifyResponseError(err)
}
func (c *Client) Watch(ctx context.Context, q *v1.Request) (*Subscription, error) {
	if q.GetOperation() == v1.Operation_OPERATION_PACKAGE_MANAGEMENT || q.GetPackageManagement() != nil {
		return nil, invalidPackageManagementRequest("package management requires PackageManagement")
	}
	if q.GetOperation() == v1.Operation_OPERATION_FILESYSTEM_OBSERVE || q.GetFilesystemObserve() != nil {
		return nil, invalidFilesystemRequest("filesystem observations require FilesystemObserve")
	}
	if q.GetOperation() == v1.Operation_OPERATION_PROCESS_DETAIL || q.GetProcessDetail() != nil {
		return nil, invalidProcessDetailRequest("process detail requires ProcessDetail")
	}
	if q.GetOperation() == v1.Operation_OPERATION_PROCESS_INVENTORY || q.GetProcessInventory() != nil {
		return nil, invalidProcessInventoryRequest("process inventory requires ProcessInventory")
	}
	if q.GetOperation() == v1.Operation_OPERATION_PROCESS_ICONS || q.GetProcessIcons() != nil {
		return nil, invalidProcessIconsRequest("process icons require ProcessIcons")
	}
	if q.GetOperation() == v1.Operation_OPERATION_SERVICE_PROCESSES || q.GetServiceProcesses() != nil {
		return nil, invalidServiceProcessesRequest("service processes require ServiceProcesses")
	}
	if q.GetOperation() == v1.Operation_OPERATION_LOGS || nativelog.HasRequest(q) {
		return nil, invalidLogRequest("native logs require LogSources or LogSubscribe")
	}
	if q.GetOperation() == v1.Operation_OPERATION_COLLECTION_POLICY || q.GetCollectionPolicy() != nil {
		return nil, invalidPolicyRequest(
			"collection policies require LoadPolicy, UnloadPolicy, ValidatePolicy or ListPolicies",
		)
	}
	s, err := c.wire.Watch(ctx, q)
	if err != nil {
		return nil, classifyResponseError(err)
	}
	return &Subscription{stream: s}, nil
}
func (c *Client) Close() error {
	err := c.wire.Close()
	if c.localLogProcess != nil {
		return errors.Join(err, c.localLogProcess.Close())
	}
	return err
}

func (c *Client) InstanceID() string { return c.wire.InstanceID() }

// ObservationEpoch identifies this negotiated connection, not the broker runtime.
func (c *Client) ObservationEpoch() string { return c.observationEpoch }

// NextObservationRevision stamps capability evidence changes on this connection.
func (c *Client) NextObservationRevision() uint64 { return c.observationRevision.Add(1) }

// CapabilityDeclaration reads one operation declaration without collecting native evidence.
// A peer that predates this query yields ErrCapabilityDeclarationUnsupported.
func (c *Client) CapabilityDeclaration(ctx context.Context, id string) (*v1.Capability, error) {
	if c.wire.CapabilityDeclarationVersion() != 1 {
		return nil, ErrCapabilityDeclarationUnsupported
	}
	b, err := c.Call(ctx, &v1.Request{Probe: "capabilities", Operation: v1.Operation_GET,
		Id: id, CapabilityDeclaration: true})
	if err != nil {
		return nil, err
	}
	if len(b.GetRecords()) != 1 || b.GetRecords()[0].GetId() != id {
		return nil, &Error{Code: v1.Code_INCOMPATIBLE_VERSION, Message: "invalid capability declaration result"}
	}
	declaration := b.GetRecords()[0].GetCapability()
	if declaration.GetDescriptor_().GetId() != id {
		return nil, &Error{Code: v1.Code_INCOMPATIBLE_VERSION, Message: "invalid capability declaration descriptor"}
	}
	return declaration, nil
}

func (s *Subscription) Recv(ctx context.Context) (*v1.Batch, error) {
	batch, err := s.stream.Recv(ctx)
	if err == nil && batch.GetFilesystemObservation() != nil {
		_ = s.stream.Close()
		return nil, invalidFilesystemResult("filesystem observation received outside its dedicated stream")
	}
	if err == nil && batch.GetPackageManagement() != nil {
		_ = s.stream.Close()
		return nil, invalidPackageManagementResult("package management received outside its dedicated method")
	}
	return batch, classifyResponseError(err)
}
func (s *Subscription) Close() error { return s.stream.Close() }

// RecvBatch waits for one batch and drains at most eight already queued batches.
// Batches remain ordered and immutable. A later error or EOF follows the returned batches.
// Recv and RecvBatch share one serialized receiver; context cancellation closes the watch.
func (s *Subscription) RecvBatch(ctx context.Context) ([]*v1.Batch, error) {
	batches, err := s.stream.RecvBatch(ctx)
	for _, batch := range batches {
		if batch.GetFilesystemObservation() != nil {
			_ = s.stream.Close()
			return nil, invalidFilesystemResult("filesystem observation received outside its dedicated stream")
		}
		if batch.GetPackageManagement() != nil {
			_ = s.stream.Close()
			return nil, invalidPackageManagementResult("package management received outside its dedicated method")
		}
	}
	return batches, classifyResponseError(err)
}

// Remote authenticates, deploys an ephemeral broker, and negotiates its API.
func Remote(ctx context.Context, options *bootstrap.Options) (*Client, error) {
	stream, err := bootstrap.Connect(ctx, options)
	if err != nil {
		return nil, err
	}
	return Dial(ctx, stream, Options{})
}

// LocalOptions supplies immutable launch authority for a local broker.
// FilesystemRoots never defaults to the working directory or the user's home.
type LocalOptions struct {
	FilesystemRoots []filesystem.RootGrant
	ServiceGrants   []servicecontrol.Grant
	// PackageManagement supplies independent, default-deny package authority.
	// An owner endpoint alone never grants native queries or upgrades.
	PackageManagement packagecontrol.Policy
	// AllowProcessControl enables independent PID-based process actions.
	// ServiceGrants never imply process-control authority.
	AllowProcessControl bool
	// AllowProcessDetail explicitly enables Darwin reads for one verified process lifetime.
	AllowProcessDetail bool
	// AllowProcessInventory independently enables files, connections and threads for verified lifetimes.
	AllowProcessInventory bool
	// AllowProcessIcons independently enables bounded native application art from Darwin process watches.
	AllowProcessIcons bool
	// AllowServiceProcesses independently enables one selected native service membership read.
	AllowServiceProcesses bool
	// AllowLogs opts into native log discovery, bounded history, and live messages, which may contain secrets.
	AllowLogs bool
	// AllowDeviceDetails opts into read-only device classification and verified local mount points.
	// It does not imply AllowDriveTopology.
	AllowDeviceDetails bool
	// AllowDriveTopology opts into block topology, drive serial numbers and WWNs, enclosures and slots
	// from sysfs. It sends no command to any device.
	AllowDriveTopology bool
	// AllowEnclosureQueries also sends read-only SES RECEIVE DIAGNOSTIC commands to enclosure
	// processors. It requires AllowDriveTopology. Some enclosure modules are reported to stall on
	// these commands and reset, dropping disks; known ones (NetApp IOM3/IOM6/IOM12) are refused.
	AllowEnclosureQueries bool
	// CollectionGrants lists the local sources session collection policies may
	// read. Nil grants nothing: policies validate but read no source.
	CollectionGrants *policyv1alpha1.CollectionGrants
}

// driveTopologyArgs returns the drive topology launch flags. Enclosure
// queries are an addition to drive topology, never a grant on their own.
func driveTopologyArgs(settings *LocalOptions) ([]string, error) {
	switch {
	case settings.AllowEnclosureQueries && !settings.AllowDriveTopology:
		return nil, fmt.Errorf("client: AllowEnclosureQueries requires AllowDriveTopology: %w", os.ErrInvalid)
	case settings.AllowEnclosureQueries:
		return []string{"--allow-drive-topology", "--allow-enclosure-queries"}, nil
	case settings.AllowDriveTopology:
		return []string{"--allow-drive-topology"}, nil
	default:
		return nil, nil
	}
}

// Local starts the same broker executable used by SSH deployment. No listener is opened.
// Options are required and must not be mutated concurrently with Local. The
// bounded launch arguments are snapshotted before start; no caller options are retained.
func Local(ctx context.Context, path string, options *LocalOptions) (*Client, error) {
	if options == nil {
		return nil, fmt.Errorf("client: LocalOptions is required: %w", os.ErrInvalid)
	}
	settings := *options
	policy, err := filesystem.EncodePolicy(settings.FilesystemRoots)
	if err != nil {
		return nil, err
	}
	servicePolicy, err := servicecontrol.EncodePolicy(settings.ServiceGrants)
	if err != nil {
		return nil, err
	}
	packagePolicy, err := packagecontrol.EncodePolicy(settings.PackageManagement)
	if err != nil {
		return nil, err
	}
	topologyArgs, err := driveTopologyArgs(&settings)
	if err != nil {
		return nil, err
	}
	collectionGrants, err := collectionpolicy.EncodeGrants(settings.CollectionGrants)
	if err != nil {
		return nil, err
	}
	if path == "" {
		path = "broker"
	}
	args := append(encodedArgs(policy, servicePolicy, packagePolicy, collectionGrants), switchArgs(&settings)...)
	args = append(args, topologyArgs...)
	stream, err := startProcess(ctx, path, settings.AllowLogs, args...)
	if err != nil {
		return nil, err
	}
	client, err := Dial(ctx, stream, Options{})
	if errors.Is(err, io.EOF) && collectionGrants != "" {
		// A broker that predates collection policies exits on the unknown flag.
		return nil, &Error{Code: v1.Code_UNSUPPORTED, Message: "the broker exited at startup; it may not support " +
			"collection policies (--collection-grants)"}
	}
	if err == nil && stream.killGroup != nil {
		client.localLogProcess = stream
	}
	return client, err
}

// encodedArgs returns the stdio flag and the encoded authority flags that
// are set, in the order the broker documents.
func encodedArgs(policy, servicePolicy, packagePolicy, collectionGrants string) []string {
	args := []string{"--stdio"}
	if policy != "" {
		args = append(args, "--filesystem-policy", policy)
	}
	if servicePolicy != "" {
		args = append(args, "--service-control-policy", servicePolicy)
	}
	if packagePolicy != "" {
		args = append(args, "--package-policy", packagePolicy)
	}
	if collectionGrants != "" {
		args = append(args, "--collection-grants", collectionGrants)
	}
	return args
}

// switchArgs returns the boolean authority flags that are set.
func switchArgs(settings *LocalOptions) []string {
	var args []string
	if settings.AllowProcessControl {
		args = append(args, "--allow-process-control")
	}
	if settings.AllowProcessDetail {
		args = append(args, "--allow-process-detail")
	}
	if settings.AllowProcessInventory {
		args = append(args, "--allow-process-inventory")
	}
	if settings.AllowProcessIcons {
		args = append(args, "--allow-process-icons")
	}
	if settings.AllowServiceProcesses {
		args = append(args, "--allow-service-processes")
	}
	if settings.AllowLogs {
		args = append(args, "--allow-logs")
	}
	if settings.AllowDeviceDetails {
		args = append(args, "--allow-device-details")
	}
	return args
}

func startProcess(ctx context.Context, path string, allowLogs bool, args ...string) (*processStream, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	cmd, killGroup := localBrokerCommand(ctx, path, args, allowLogs)
	if runtime.GOOS == "windows" {
		if err := prepareWindowsBrokerCommand(cmd); err != nil {
			return nil, err
		}
	}
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, output, err := os.Pipe()
	if err != nil {
		_ = in.Close()
		return nil, err
	}
	cmd.Stdout = output
	// Diagnostics stay separate from protocol data and are not retained by the SDK.
	cmd.Stderr = io.Discard
	if err = cmd.Start(); err != nil {
		_ = in.Close()
		_ = out.Close()
		_ = output.Close()
		return nil, err
	}
	_ = output.Close()
	stream := &processStream{in: in, out: out, cmd: cmd, done: make(chan struct{}), killGroup: killGroup}
	go func() { _ = cmd.Wait(); close(stream.done) }()
	return stream, nil
}

const (
	windowsCommandLineLimit   = 32767
	windowsArgumentQuoteUnits = 2
)

func prepareWindowsBrokerCommand(cmd *exec.Cmd) error {
	if cmd.Err != nil {
		return cmd.Err
	}
	path, err := filepath.Abs(cmd.Path)
	if err != nil {
		return err
	}
	if err = validateWindowsBrokerCommandLine(path, cmd.Args[1:]); err != nil {
		return err
	}
	// Count and launch the same resolved executable, including argv[0].
	cmd.Path = path
	cmd.Args[0] = path
	return nil
}

func validateWindowsBrokerCommandLine(path string, args []string) error {
	units := windowsArgumentUnits(path) + 1 // Include the terminating UTF-16 NUL.
	for _, argument := range args {
		units += 1 + windowsArgumentUnits(argument)
	}
	if units > windowsCommandLineLimit {
		return fmt.Errorf("client: Windows broker command line exceeds 32767 UTF-16 code units: %w", os.ErrInvalid)
	}
	return nil
}

// windowsArgumentUnits counts syscall.EscapeArg output without constructing it.
func windowsArgumentUnits(argument string) int {
	if argument == "" {
		return windowsArgumentQuoteUnits
	}
	units, slashes := 0, 0
	quoted := false
	for _, character := range argument {
		switch character {
		case '\\':
			units++
			slashes++
			continue
		case '"':
			units += slashes + 1
		case ' ', '\t':
			quoted = true
		}
		units += utf16.RuneLen(character)
		slashes = 0
	}
	if quoted {
		units += windowsArgumentQuoteUnits + slashes
	}
	return units
}

type processStream struct {
	in        io.WriteCloser
	out       io.ReadCloser
	cmd       *exec.Cmd
	once      sync.Once
	done      chan struct{}
	killGroup func() error
	closeErr  error
}

func (s *processStream) Read(b []byte) (int, error)  { return s.out.Read(b) }
func (s *processStream) Write(b []byte) (int, error) { return s.in.Write(b) }
func (s *processStream) Close() error {
	s.once.Do(func() {
		_ = s.in.Close()
		_ = s.out.Close()
		if s.killGroup != nil {
			s.closeErr = s.closeLogProcess()
		} else {
			_ = s.cmd.Process.Kill()
			<-s.done
		}
	})
	return s.closeErr
}

const (
	localLogCloseGrace = 750 * time.Millisecond
	localLogReapGrace  = 500 * time.Millisecond
)

func (s *processStream) closeLogProcess() error {
	select {
	case <-s.done:
		return nil
	default:
	}
	timer := time.NewTimer(localLogCloseGrace)
	defer timer.Stop()
	select {
	case <-s.done:
		return nil
	case <-timer.C:
	}

	err := s.killGroup()
	if errors.Is(err, os.ErrProcessDone) {
		err = nil
	}
	timer.Reset(localLogReapGrace)
	select {
	case <-s.done:
		return err
	case <-timer.C:
		return errors.Join(err, errors.New("client: local broker did not exit after termination"))
	}
}

// View reconstructs one watch's state. A snapshot becomes visible atomically at SNAPSHOT_END.
// View is intentionally separate from transport so applications can persist events themselves.
type View struct {
	mu                sync.RWMutex
	records           map[string]*v1.Record
	pending           map[string]*v1.Record
	instance          string
	generation        string
	sequence          uint64
	state             v1.SyncState
	snapshot          bool
	pendingInstance   string
	pendingGeneration string
	pendingSequence   uint64
	resync            bool
}

// ResumeToken identifies a committed source view, including its non-reused lifetime.
type ResumeToken struct {
	InstanceID       string `json:"instance_id"`
	SourceGeneration string `json:"source_generation"`
	Sequence         uint64 `json:"sequence"`
}

var ErrResync = errors.New("watch state requires resynchronization")

// Apply validates and applies one batch without publishing incomplete snapshots.
func (v *View) Apply(batch *v1.Batch) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if err := v.applyBatch(batch); err != nil {
		v.state = v1.SyncState_SYNC_RESYNC_REQUIRED
		v.resync = true
		v.pending = nil
		v.snapshot = false
		return err
	}
	return nil
}

func (v *View) applyBatch(batch *v1.Batch) error {
	if err := v.validateBatch(batch); err != nil {
		return err
	}
	switch batch.GetKind() {
	case v1.EventKind_SNAPSHOT_START:
		return v.beginSnapshot(batch)
	case v1.EventKind_SNAPSHOT:
		return v.addSnapshotRecords(batch)
	case v1.EventKind_SNAPSHOT_END:
		return v.commitSnapshot(batch)
	case v1.EventKind_CREATE, v1.EventKind_UPDATE, v1.EventKind_DELETE:
		return v.applyDelta(batch)
	case v1.EventKind_PROGRESS:
		if v.resync || v.snapshot || v.records == nil || batch.GetSequence() != v.sequence ||
			len(batch.GetRecords()) != 0 {
			return ErrResync
		}
		return nil
	case v1.EventKind_GAP, v1.EventKind_RESET:
		return ErrResync
	default:
		return ErrResync
	}
}

func (v *View) validateBatch(batch *v1.Batch) error {
	if batch == nil || batch.GetInstanceId() == "" || batch.GetFilesystemObservation() != nil ||
		batch.GetPackageManagement() != nil || batch.GetProcessDetail() != nil || batch.GetProcessInventory() != nil ||
		batch.GetProcessIcons() != nil || batch.GetServiceProcesses() != nil || nativelog.HasBatch(batch) {
		return ErrResync
	}
	if batch.GetSyncState() != v1.SyncState_SYNCHRONIZED && batch.GetSyncState() != v1.SyncState_PARTIAL {
		return ErrResync
	}
	if batch.GetKind() != v1.EventKind_SNAPSHOT_START && !v.matchesSource(batch) {
		return ErrResync
	}
	seen := make(map[string]struct{}, len(batch.GetRecords()))
	for _, record := range batch.GetRecords() {
		if record == nil || record.GetId() == "" {
			return ErrResync
		}
		if _, duplicate := seen[record.GetId()]; duplicate {
			return ErrResync
		}
		seen[record.GetId()] = struct{}{}
	}
	return nil
}

func (v *View) matchesSource(batch *v1.Batch) bool {
	instance, generation := v.instance, v.generation
	if v.snapshot {
		instance, generation = v.pendingInstance, v.pendingGeneration
	}
	return (instance == "" || instance == batch.GetInstanceId()) && generation == batch.GetSourceGeneration()
}

func (v *View) beginSnapshot(batch *v1.Batch) error {
	if len(batch.GetRecords()) != 0 {
		return ErrResync
	}
	v.pending = make(map[string]*v1.Record)
	v.snapshot = true
	v.pendingInstance = batch.GetInstanceId()
	v.pendingGeneration = batch.GetSourceGeneration()
	v.pendingSequence = batch.GetSequence()
	if !v.resync {
		v.state = v1.SyncState_PARTIAL
	}
	return nil
}

func (v *View) addSnapshotRecords(batch *v1.Batch) error {
	if !v.snapshot || batch.GetSequence() != v.pendingSequence {
		return ErrResync
	}
	for _, record := range batch.GetRecords() {
		if _, duplicate := v.pending[record.GetId()]; duplicate {
			return ErrResync
		}
	}
	for _, record := range batch.GetRecords() {
		v.pending[record.GetId()] = proto.CloneOf(record)
	}
	return nil
}

func (v *View) commitSnapshot(batch *v1.Batch) error {
	if !v.snapshot || batch.GetSequence() != v.pendingSequence || len(batch.GetRecords()) != 0 {
		return ErrResync
	}
	v.records = v.pending
	v.pending = nil
	v.snapshot = false
	v.state = batch.GetSyncState()
	v.instance = v.pendingInstance
	v.generation = v.pendingGeneration
	v.sequence = v.pendingSequence
	v.resync = false
	return nil
}

func (v *View) applyDelta(batch *v1.Batch) error {
	if v.resync || v.snapshot || v.records == nil || v.sequence == ^uint64(0) || batch.GetSequence() != v.sequence+1 {
		return ErrResync
	}
	for _, record := range batch.GetRecords() {
		if batch.GetKind() == v1.EventKind_DELETE {
			delete(v.records, record.GetId())
		} else {
			v.records[record.GetId()] = proto.CloneOf(record)
		}
	}
	v.sequence = batch.GetSequence()
	v.state = batch.GetSyncState()
	return nil
}
func (v *View) Snapshot() ([]*v1.Record, string, uint64, v1.SyncState) {
	v.mu.RLock()
	defer v.mu.RUnlock()
	out := make([]*v1.Record, 0, len(v.records))
	for _, record := range v.records {
		out = append(out, proto.CloneOf(record))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].GetId() < out[j].GetId() })
	return out, v.instance, v.sequence, v.state
}

// ResumeToken returns only a completed, source-qualified view suitable for replay.
func (v *View) ResumeToken() (ResumeToken, error) {
	v.mu.RLock()
	defer v.mu.RUnlock()
	if v.snapshot || v.resync || v.records == nil || v.generation == "" {
		return ResumeToken{}, ErrResync
	}
	return ResumeToken{InstanceID: v.instance, SourceGeneration: v.generation, Sequence: v.sequence}, nil
}

func (c *Client) Processes(ctx context.Context) (*v1.Batch, error) {
	return c.Call(ctx, &v1.Request{Probe: "processes"})
}
func (c *Client) HostMetrics(ctx context.Context) (*v1.Batch, error) {
	return c.Call(ctx, &v1.Request{Probe: "host.metrics"})
}

// HostSensors reads the first page of Linux hwmon sensor channels.
func (c *Client) HostSensors(ctx context.Context) (*v1.Batch, error) {
	return c.Call(ctx, &v1.Request{Probe: "host.sensors"})
}

// HostZFS reads the OpenZFS cache and pool state records.
func (c *Client) HostZFS(ctx context.Context) (*v1.Batch, error) {
	return c.Call(ctx, &v1.Request{Probe: "host.zfs"})
}

func (c *Client) Sockets(ctx context.Context) (*v1.Batch, error) {
	return c.Call(ctx, &v1.Request{Probe: "network.sockets"})
}

func invalidPolicyRequest(message string) error {
	return &Error{Code: v1.Code_INVALID_ARGUMENT, Message: message}
}
