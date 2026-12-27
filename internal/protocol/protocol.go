package protocol

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"strings"
	"time"
	"unicode/utf8"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/nativelog"
	"github.com/omniviewdev/systems-broker/internal/processicon"
	"github.com/omniviewdev/systems-broker/internal/processinventory"
	"github.com/omniviewdev/systems-broker/internal/serviceprocesses"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	wireVersion                uint32 = 1
	implementation                    = "systems-broker/wire-1"
	defaultHeartbeatInterval          = 15 * time.Second
	heartbeatTimeoutRatio             = 3
	maxInstanceIDBytes                = 256
	maxStatusMessageBytes             = 512
	maxStatusReasonBytes              = 64
	statusEnvelopeBytes               = 5
	instanceIDEntropyBytes            = 16
	managementContractVersion  uint32 = 1
	managementProbe                   = "packages.management"
	managementMaxRequestBytes         = 64 << 10
	managementMaxResponseBytes        = 512 << 10
	strictMessageMaxFields            = 64
	requestProbeField                 = 1
	requestOperationField             = 2
	requestTimeoutField               = 12
	requestManagementField            = 18
	batchManagementField              = 17
)

var ErrClosed = errors.New("broker protocol connection closed")

// Options bounds one connection. Zero values select documented defaults.
// Client operations reserve their complete InitialWindow until terminal delivery and drain.
// The connection byte budget can therefore admit fewer operations than MaxStreams.
type Options struct {
	MaxFrame          uint32
	MaxStreams        int
	InitialWindow     uint64
	HeartbeatInterval time.Duration
	HeartbeatTimeout  time.Duration
	InstanceID        string
}

// Error is a safe, structured remote or local operation status.
type Error struct {
	Code    v1.Code
	Message string
	// Reason is an optional stable refinement of Code sent by newer brokers.
	Reason string
}

func (e *Error) Error() string {
	if e.Message != "" {
		return e.Message
	}
	return e.Code.String()
}

func (e *Error) Unwrap() error {
	switch e.Code {
	case v1.Code_CANCELLED:
		return context.Canceled
	case v1.Code_DEADLINE_EXCEEDED:
		return context.DeadlineExceeded
	case v1.Code_OK, v1.Code_INVALID_ARGUMENT, v1.Code_UNSUPPORTED, v1.Code_PERMISSION_DENIED,
		v1.Code_POLICY_DENIED, v1.Code_NOT_FOUND, v1.Code_RESOURCE_GONE, v1.Code_STALE_IDENTITY,
		v1.Code_RESOURCE_EXHAUSTED, v1.Code_INTERNAL, v1.Code_TRANSPORT, v1.Code_DATA_GAP,
		v1.Code_RESYNC_REQUIRED, v1.Code_INCOMPATIBLE_VERSION:
		return nil
	}
	return nil
}

func status(code v1.Code, message string) error { return &Error{Code: code, Message: message} }

func normalize(o Options) (Options, error) {
	if o.MaxFrame == 0 {
		o.MaxFrame = DefaultMaxFrame
	}
	if o.MaxFrame < frameHeader || o.MaxFrame > HardMaxFrame {
		return o, status(v1.Code_INVALID_ARGUMENT, "MaxFrame must be between 6 and 8388608")
	}
	if o.MaxStreams == 0 {
		o.MaxStreams = maxStreams
	}
	if o.MaxStreams < 1 || o.MaxStreams > maxStreams {
		return o, status(v1.Code_INVALID_ARGUMENT, "MaxStreams must be between 1 and 32")
	}
	if o.InitialWindow == 0 {
		o.InitialWindow = uint64(DefaultMaxFrame)
	}
	if o.InitialWindow > uint64(maxPendingBytes) {
		return o, status(v1.Code_INVALID_ARGUMENT, "InitialWindow exceeds 8388608 payload bytes")
	}
	if o.HeartbeatInterval == 0 {
		o.HeartbeatInterval = defaultHeartbeatInterval
		if o.HeartbeatTimeout > 0 {
			o.HeartbeatInterval = o.HeartbeatTimeout / heartbeatTimeoutRatio
		}
	}
	if o.HeartbeatTimeout == 0 {
		if o.HeartbeatInterval > time.Duration(math.MaxInt64/heartbeatTimeoutRatio) {
			return o, status(v1.Code_INVALID_ARGUMENT, "HeartbeatInterval is too large")
		}
		o.HeartbeatTimeout = heartbeatTimeoutRatio * o.HeartbeatInterval
	}
	if o.HeartbeatInterval <= 0 || o.HeartbeatTimeout <= o.HeartbeatInterval {
		return o, status(v1.Code_INVALID_ARGUMENT, "heartbeat timeout must exceed a positive interval")
	}
	if len(o.InstanceID) > maxInstanceIDBytes || !utf8.ValidString(o.InstanceID) {
		return o, status(v1.Code_INVALID_ARGUMENT, "InstanceID must be valid UTF-8 and at most 256 bytes")
	}
	return o, nil
}

func wireStatus(err error) *v1.Error {
	p := &v1.Error{Code: v1.Code_INTERNAL, Message: "handler failed"}
	var remote *Error
	var ext *extension.Error
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		p.Code, p.Message = v1.Code_DEADLINE_EXCEEDED, "request deadline exceeded"
	case errors.Is(err, context.Canceled):
		p.Code, p.Message = v1.Code_CANCELLED, "request cancelled"
	case errors.As(err, &remote):
		p.Code, p.Message, p.Reason = remote.Code, remote.Message, remote.Reason
	case errors.As(err, &ext):
		p.Code, p.Message, p.Reason = ext.Code, ext.Message, ext.Reason
	}
	if p.GetCode() <= v1.Code_OK || p.GetCode() > v1.Code_INCOMPATIBLE_VERSION {
		p.Code, p.Message, p.Reason = v1.Code_INTERNAL, "handler returned an invalid status", ""
	}
	if len(p.GetMessage()) > maxStatusMessageBytes {
		p.Message = p.GetMessage()[:maxStatusMessageBytes]
	}
	p.Message = strings.ToValidUTF8(p.GetMessage(), "")
	if len(p.GetReason()) > maxStatusReasonBytes || !utf8.ValidString(p.GetReason()) {
		p.Reason = ""
	}
	return p
}

func statusPayload(err error) []byte {
	return encodeStatus(err, int(handshakeMax-frameHeader))
}

func (c *session) statusPayload(err error) []byte {
	return encodeStatus(err, int(c.maximum-frameHeader))
}

func encodeStatus(err error, maximum int) []byte {
	p := wireStatus(err)
	if proto.Size(p) > maximum {
		// The optional reason goes first, so that the code and message keep the
		// shape that peers without reasons already understand.
		p.Reason = ""
	}
	if proto.Size(p) > maximum {
		// Reserve the code, message tag, and two-byte message length.
		messageLimit := max(0, maximum-statusEnvelopeBytes)
		p.Message = strings.ToValidUTF8(p.GetMessage()[:min(len(p.GetMessage()), messageLimit)], "")
	}
	payload, _ := proto.Marshal(p)
	return payload
}

func decodeStatus(p []byte, allowOK bool) (*Error, error) {
	var e v1.Error
	if err := proto.Unmarshal(p, &e); err != nil {
		return nil, invalid("malformed error status")
	}
	if e.GetCode() < v1.Code_OK || e.GetCode() > v1.Code_INCOMPATIBLE_VERSION ||
		(!allowOK && e.GetCode() == v1.Code_OK) {
		return nil, invalid("invalid error code")
	}
	return &Error{Code: e.GetCode(), Message: e.GetMessage(), Reason: e.GetReason()}, nil
}

type negotiated struct {
	maximum            uint32
	window             uint64
	instance           string
	declarationVersion uint32
}

func handshake(ctx context.Context, rw io.ReadWriteCloser, o Options, server bool) (_ negotiated, err error) {
	hctx, cancel := context.WithTimeout(ctx, o.HeartbeatTimeout)
	stop := context.AfterFunc(hctx, func() { _ = rw.Close() })
	defer func() {
		stop()
		if hctx.Err() != nil {
			err = hctx.Err()
		}
		cancel()
		if err != nil {
			_ = rw.Close()
		}
	}()
	if server {
		return serverHandshake(rw, &o)
	}
	return clientHandshake(rw, &o)
}

func clientHandshake(rw io.ReadWriter, o *Options) (negotiated, error) {
	p, err := proto.Marshal(&v1.Hello{MinVersion: wireVersion, MaxVersion: wireVersion,
		MaxFrame: o.MaxFrame, InitialWindow: o.InitialWindow, Implementation: implementation})
	if err != nil {
		return negotiated{}, err
	}
	if err = writeFrame(rw, frame{typ: frameHello, payload: p}, handshakeMax); err != nil {
		return negotiated{}, err
	}
	f, err := readFrame(rw, handshakeMax)
	if err != nil {
		return negotiated{}, err
	}
	if f.typ == frameError && f.stream == 0 {
		remote, decodeErr := decodeStatus(f.payload, false)
		if decodeErr != nil {
			return negotiated{}, decodeErr
		}
		return negotiated{}, remote
	}
	if f.typ != frameWelcome {
		return negotiated{}, invalid("expected WELCOME")
	}
	var w v1.Welcome
	if err = proto.Unmarshal(f.payload, &w); err != nil {
		return negotiated{}, invalid("malformed WELCOME")
	}
	if w.GetVersion() != wireVersion || w.GetMaxFrame() < frameHeader || w.GetMaxFrame() > o.MaxFrame ||
		w.GetInitialWindow() == 0 || w.GetInitialWindow() > o.InitialWindow ||
		len(w.GetInstanceId()) > maxInstanceIDBytes || w.GetInstanceId() == "" {
		return negotiated{}, invalid("invalid negotiated parameters")
	}
	return negotiated{maximum: w.GetMaxFrame(), window: w.GetInitialWindow(), instance: w.GetInstanceId(),
		declarationVersion: w.GetCapabilityDeclarationVersion()}, nil
}
func serverHandshake(rw io.ReadWriter, o *Options) (negotiated, error) {
	var n negotiated
	f, err := readFrame(rw, handshakeMax)
	if err != nil {
		return n, err
	}
	if f.typ != frameHello {
		return n, invalid("expected HELLO")
	}
	var h v1.Hello
	if err = proto.Unmarshal(f.payload, &h); err != nil {
		return n, invalid("malformed HELLO")
	}
	if h.GetMinVersion() == 0 || h.GetMinVersion() > wireVersion ||
		h.GetMaxVersion() < wireVersion || h.GetMinVersion() > h.GetMaxVersion() {
		err = status(v1.Code_INCOMPATIBLE_VERSION, "wire version 1 is required")
		_ = writeFrame(rw, frame{typ: frameError, payload: statusPayload(err)}, handshakeMax)
		return n, err
	}
	if h.GetMaxFrame() < frameHeader || h.GetMaxFrame() > HardMaxFrame || h.GetInitialWindow() == 0 ||
		h.GetInitialWindow() > uint64(maxPendingBytes) {
		err = invalid("invalid HELLO limits")
		_ = writeFrame(
			rw,
			frame{typ: frameError, payload: statusPayload(status(v1.Code_INVALID_ARGUMENT, "invalid HELLO limits"))},
			handshakeMax,
		)
		return n, err
	}
	n.maximum, n.window, n.instance = min(
		o.MaxFrame,
		h.GetMaxFrame(),
	), min(
		o.InitialWindow,
		h.GetInitialWindow(),
	), o.InstanceID
	if n.instance == "" {
		var id [instanceIDEntropyBytes]byte
		if _, err = rand.Read(id[:]); err != nil {
			return n, fmt.Errorf("create broker instance ID: %w", err)
		}
		n.instance = hex.EncodeToString(id[:])
	}
	p, marshalErr := proto.Marshal(&v1.Welcome{Version: wireVersion, MaxFrame: n.maximum,
		InitialWindow: n.window, InstanceId: n.instance, Implementation: implementation,
		CapabilityDeclarationVersion: 1})
	if marshalErr != nil {
		return n, marshalErr
	}
	if err = writeFrame(rw, frame{typ: frameWelcome, payload: p}, handshakeMax); err != nil {
		return n, err
	}
	return n, nil
}

// Handler owns request processing. It must honor ctx and treat emitted batches as immutable until emit returns.
// The emit function is safe for concurrent calls and applies bounded backpressure.
type Handler func(context.Context, *v1.Request, func(*v1.Batch) error) error

// Client multiplexes bounded operations over an owned bidirectional transport.
type Client struct {
	session            *session
	declarationVersion uint32
}

// Dial negotiates version 1. Dial owns rw, including when negotiation fails.
func Dial(ctx context.Context, rw io.ReadWriteCloser, options Options) (*Client, error) {
	o, err := normalize(options)
	if err != nil {
		return nil, err
	}
	if rw == nil {
		return nil, status(v1.Code_INVALID_ARGUMENT, "nil transport")
	}
	n, err := handshake(ctx, rw, o, false)
	if err != nil {
		return nil, err
	}
	c := newSession(ctx, rw, o, n, nil)
	c.start()
	return &Client{session: c, declarationVersion: n.declarationVersion}, nil
}

// Serve negotiates version 1 and serves until cancellation, GOAWAY, or transport failure.
// It owns rw. A handler must return promptly after its context is cancelled.
func Serve(ctx context.Context, rw io.ReadWriteCloser, options Options, handler Handler) error {
	o, err := normalize(options)
	if err != nil {
		return err
	}
	if rw == nil || handler == nil {
		return status(v1.Code_INVALID_ARGUMENT, "transport and handler are required")
	}
	n, err := handshake(ctx, rw, o, true)
	if err != nil {
		return err
	}
	c := newSession(ctx, rw, o, n, handler)
	c.start()
	<-c.done
	c.mu.Lock()
	err = c.err
	c.mu.Unlock()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(err, ErrClosed) {
		return nil
	}
	return err
}

func (c *Client) InstanceID() string { return c.session.instance }

func (c *Client) CapabilityDeclarationVersion() uint32 { return c.declarationVersion }

// Close sends GOAWAY when the transport is writable and always releases the transport promptly.
func (c *Client) Close() error {
	c.session.closeGracefully(ErrClosed)
	<-c.session.done
	return nil
}

func streamingRequest(request *v1.Request) bool {
	operation := request.GetOperation()
	return operation == v1.Operation_WATCH || operation == v1.Operation_HISTORY ||
		operation == v1.Operation_OPERATION_FILESYSTEM_OBSERVE ||
		operation == v1.Operation_OPERATION_LOGS && request.GetLogs().GetSubscribe() != nil
}

// responseDomain keeps bounded selectors needed to verify the typed reply.
type responseDomain struct {
	operation        v1.Operation
	managementAction protoreflect.FieldNumber
	inventorySection v1.ProcessInventorySection
	iconKeys         []string
	serviceProcesses *v1.ServiceProcessesRequest
	logStream        *nativelog.Stream
	logHistory       *v1.LogHistoryRequest
}

func responseDomainForRequest(request *v1.Request) responseDomain {
	domain := responseDomain{operation: request.GetOperation()}
	if management := request.GetPackageManagement(); management != nil {
		domain.managementAction = managementBranch(management.ProtoReflect(), "action")
	}
	domain.inventorySection = request.GetProcessInventory().GetSection()
	domain.iconKeys = request.GetProcessIcons().GetKeys()
	domain.serviceProcesses = request.GetServiceProcesses()
	if subscription := request.GetLogs().GetSubscribe(); subscription != nil {
		domain.logStream = &nativelog.Stream{
			SourceID:  subscription.GetSourceId(),
			StartMode: subscription.GetStartMode(),
		}
	}
	domain.logHistory = request.GetLogs().GetHistory()
	return domain
}

func managementBranch(message protoreflect.Message, name protoreflect.Name) protoreflect.FieldNumber {
	oneof := message.Descriptor().Oneofs().ByName(name)
	if field := message.WhichOneof(oneof); field != nil {
		return field.Number()
	}
	return 0
}

func domainPayloadMatches(
	operation v1.Operation,
	filesystem, serviceControl, observation, management, detail, inventory, icons, membership, policies bool,
) bool {
	count := 0
	for _, present := range [...]bool{
		filesystem, serviceControl, observation, management, detail, inventory, icons, membership, policies,
	} {
		if present {
			count++
		}
	}
	if count > 1 {
		return false
	}
	switch {
	case filesystem:
		return operation == v1.Operation_OPERATION_FILESYSTEM
	case serviceControl:
		return operation == v1.Operation_OPERATION_SERVICE_CONTROL
	case observation:
		return operation == v1.Operation_OPERATION_FILESYSTEM_OBSERVE
	case management:
		return operation == v1.Operation_OPERATION_PACKAGE_MANAGEMENT
	case detail:
		return operation == v1.Operation_OPERATION_PROCESS_DETAIL
	case inventory:
		return operation == v1.Operation_OPERATION_PROCESS_INVENTORY
	case icons:
		return operation == v1.Operation_OPERATION_PROCESS_ICONS
	case membership:
		return operation == v1.Operation_OPERATION_SERVICE_PROCESSES
	case policies:
		return operation == v1.Operation_OPERATION_COLLECTION_POLICY
	default:
		// Older domains retain their existing domain-level missing-payload validation.
		return operation != v1.Operation_OPERATION_PACKAGE_MANAGEMENT &&
			operation != v1.Operation_OPERATION_PROCESS_DETAIL &&
			operation != v1.Operation_OPERATION_PROCESS_INVENTORY &&
			operation != v1.Operation_OPERATION_PROCESS_ICONS &&
			operation != v1.Operation_OPERATION_SERVICE_PROCESSES &&
			operation != v1.Operation_OPERATION_COLLECTION_POLICY
	}
}

func validateRequestDomain(request *v1.Request, size int) error {
	operation := request.GetOperation()
	if operation < v1.Operation_LIST || operation > v1.Operation_OPERATION_COLLECTION_POLICY {
		return status(v1.Code_INVALID_ARGUMENT, "unknown operation")
	}
	if operation == v1.Operation_OPERATION_LOGS {
		if !nativelog.ValidRequest(request, size) {
			return status(v1.Code_INVALID_ARGUMENT, "native logs require one dedicated bounded operation")
		}
		return nil
	}
	if nativelog.HasRequest(request) {
		return status(v1.Code_INVALID_ARGUMENT, "native logs require their dedicated operation")
	}
	if !domainPayloadMatches(request.GetOperation(), request.GetFilesystem() != nil,
		request.GetServiceControl() != nil, request.GetFilesystemObserve() != nil,
		request.GetPackageManagement() != nil, request.GetProcessDetail() != nil, request.GetProcessInventory() != nil,
		request.GetProcessIcons() != nil, request.GetServiceProcesses() != nil, request.GetCollectionPolicy() != nil) {
		return status(v1.Code_INVALID_ARGUMENT, "request contains a missing or mixed domain payload")
	}
	if request.GetServiceProcesses() != nil && !serviceprocesses.ValidRequest(request, size) {
		return status(
			v1.Code_INVALID_ARGUMENT,
			"service processes require a dedicated request for one exact native service",
		)
	}
	if request.GetProcessIcons() != nil && !processicon.ValidRequest(request, size) {
		return status(v1.Code_INVALID_ARGUMENT, "process icons require a bounded set of distinct opaque keys")
	}
	if inventory := request.GetProcessInventory(); inventory != nil &&
		(request.GetProbe() != processinventory.Probe || !processinventory.ValidSection(inventory.GetSection()) ||
			!processinventory.ValidRef(inventory.GetRef())) {
		return status(v1.Code_INVALID_ARGUMENT, "process inventory requires one section and a complete lifetime")
	}
	if request.GetPackageManagement() == nil {
		return nil
	}
	if request.GetProbe() != managementProbe || !managementRequestEnvelope(request.ProtoReflect()) {
		return status(v1.Code_INVALID_ARGUMENT, "package management forbids telemetry selectors and other domains")
	}
	if request.GetPackageManagement().GetContractVersion() != managementContractVersion {
		return status(v1.Code_INVALID_ARGUMENT, "package management requires contract version 1")
	}
	if size > managementMaxRequestBytes {
		return status(v1.Code_RESOURCE_EXHAUSTED, "package management request exceeds byte limit")
	}
	if !strictManagementMessage(request.ProtoReflect()) {
		return status(v1.Code_INVALID_ARGUMENT, "package management requires known fields and exactly one typed action")
	}
	return nil
}

func managementRequestEnvelope(message protoreflect.Message) bool {
	fields := message.Descriptor().Fields()
	for index := range fields.Len() {
		field := fields.Get(index)
		if !message.Has(field) {
			continue
		}
		number := field.Number()
		if number != requestProbeField && number != requestOperationField &&
			number != requestTimeoutField && number != requestManagementField {
			return false
		}
	}
	return true
}

func validateResponseDomain(domain responseDomain, batch *v1.Batch, size int) error {
	if domain.operation == v1.Operation_OPERATION_LOGS {
		var valid bool
		switch {
		case domain.logStream != nil:
			valid = domain.logStream.AcceptResponse(batch, size)
		case domain.logHistory != nil:
			valid = nativelog.ValidHistoryResponse(batch, size, domain.logHistory)
		default:
			valid = nativelog.ValidDiscoveryResponse(batch, size)
		}
		if valid {
			return nil
		}
		return invalid("native log response exceeds bounds or does not match the selected operation and source")
	}
	if nativelog.HasBatch(batch) {
		return invalid("native log response received outside its dedicated operation")
	}
	if !domainPayloadMatches(domain.operation, batch.GetFilesystem() != nil,
		batch.GetServiceControl() != nil, batch.GetFilesystemObservation() != nil,
		batch.GetPackageManagement() != nil, batch.GetProcessDetail() != nil, batch.GetProcessInventory() != nil,
		batch.GetProcessIcons() != nil, batch.GetServiceProcesses() != nil, batch.GetCollectionPolicy() != nil) {
		return invalid("response contains a missing or mixed domain payload")
	}
	if !validCollectionPolicyBatch(batch, size) {
		return invalid("collection policy response exceeds bounds or carries records that are not capabilities")
	}
	if batch.GetServiceProcesses() != nil && !serviceprocesses.ValidBatch(batch, size, domain.serviceProcesses) {
		return invalid("service process response exceeds bounds or does not match the selected service")
	}
	if batch.GetProcessIcons() != nil && !processicon.ValidResult(batch, size, domain.iconKeys) {
		return invalid("process icons response exceeds bounds or does not match the requested keys")
	}
	if inventory := batch.GetProcessInventory(); inventory != nil &&
		(size > processinventory.MaxResponseBytes || !processinventory.MatchesSection(inventory, domain.inventorySection)) {
		return invalid("process inventory response exceeds bounds or does not match the requested section")
	}
	management := batch.GetPackageManagement()
	if management == nil {
		return nil
	}
	if management.GetContractVersion() != managementContractVersion ||
		!managementResponseEnvelope(batch.ProtoReflect()) ||
		!strictManagementMessage(batch.ProtoReflect()) {
		return invalid("package management response has invalid version, fields, or result union")
	}
	if size > managementMaxResponseBytes {
		return invalid("package management response exceeds byte limit")
	}
	if managementBranch(management.ProtoReflect(), "result") != domain.managementAction {
		return invalid("package management response does not match request action")
	}
	return nil
}

func managementResponseEnvelope(message protoreflect.Message) bool {
	fields := message.Descriptor().Fields()
	for index := range fields.Len() {
		field := fields.Get(index)
		if field.Number() != batchManagementField && message.Has(field) {
			return false
		}
	}
	return true
}

func strictManagementMessage(message protoreflect.Message) bool {
	if !message.IsValid() || len(message.GetUnknown()) != 0 {
		return false
	}
	descriptor := message.Descriptor()
	oneofs := descriptor.Oneofs()
	for index := range oneofs.Len() {
		oneof := oneofs.Get(index)
		if !oneof.IsSynthetic() && message.WhichOneof(oneof) == nil {
			return false
		}
	}
	fields := descriptor.Fields()
	for index := range fields.Len() {
		field := fields.Get(index)
		if message.Has(field) && !strictManagementValue(field, message.Get(field)) {
			return false
		}
	}
	return true
}

func strictManagementValue(field protoreflect.FieldDescriptor, value protoreflect.Value) bool {
	if field.IsMap() {
		return false
	}
	if !field.IsList() {
		return strictManagementScalar(field, value)
	}
	list := value.List()
	for index := range list.Len() {
		if !strictManagementScalar(field, list.Get(index)) {
			return false
		}
	}
	return true
}

func strictManagementScalar(field protoreflect.FieldDescriptor, value protoreflect.Value) bool {
	switch field.Kind() {
	case protoreflect.MessageKind, protoreflect.GroupKind:
		return strictManagementMessage(value.Message())
	case protoreflect.EnumKind:
		return field.Enum().Values().ByNumber(value.Enum()) != nil
	case protoreflect.StringKind:
		return utf8.ValidString(value.String())
	case protoreflect.BoolKind, protoreflect.Int32Kind, protoreflect.Sint32Kind, protoreflect.Uint32Kind,
		protoreflect.Int64Kind, protoreflect.Sint64Kind, protoreflect.Uint64Kind,
		protoreflect.Sfixed32Kind, protoreflect.Fixed32Kind, protoreflect.FloatKind,
		protoreflect.Sfixed64Kind, protoreflect.Fixed64Kind, protoreflect.DoubleKind, protoreflect.BytesKind:
		return true
	default:
		return false
	}
}

// strictDomainWire rejects duplicate singular fields and mixed oneofs before
// protobuf's merge and last-one-wins rules can erase the conflicting evidence.
func strictDomainWire(raw []byte, descriptor protoreflect.MessageDescriptor) bool {
	return strictEnvelopeWire(raw, descriptor, 0)
}

// A nonzero payload restricts the root Batch to instance_id and one log result.
func strictEnvelopeWire(raw []byte, descriptor protoreflect.MessageDescriptor, payload protowire.Number) bool {
	if descriptor.Fields().Len() > strictMessageMaxFields ||
		descriptor.Oneofs().Len() > strictMessageMaxFields {
		return false
	}
	var fields, oneofs uint64
	var repeated int
	maxRepeated := maxRepeatedFields(descriptor)
	for len(raw) != 0 {
		number, wireType, tagBytes := protowire.ConsumeTag(raw)
		if tagBytes < 0 || payload != 0 && number != 6 && number != payload {
			return false
		}
		valueBytes := protowire.ConsumeFieldValue(number, wireType, raw[tagBytes:])
		field := descriptor.Fields().ByNumber(number)
		if valueBytes < 0 || field == nil || !strictManagementField(field, &fields, &oneofs) {
			return false
		}
		if maxRepeated != 0 && field.IsList() {
			repeated++
			if repeated > maxRepeated {
				return false
			}
		}
		if field.Message() != nil && !strictNestedWire(raw[tagBytes:], wireType, field.Message()) {
			return false
		}
		raw = raw[tagBytes+valueBytes:]
	}
	return true
}

// maxRepeatedFields bounds list entries in the log messages that carry many; zero means unbounded.
func maxRepeatedFields(descriptor protoreflect.MessageDescriptor) int {
	switch descriptor.FullName() {
	case "broker.v1.LogSourcesResult":
		return nativelog.MaxSources
	case "broker.v1.LogBatch":
		return nativelog.MaxBatchEntries
	case "broker.v1.LogHistoryResult":
		return nativelog.MaxHistoryEntries
	default:
		return 0
	}
}

// strictNestedWire checks a message field whose value starts at raw.
func strictNestedWire(raw []byte, wireType protowire.Type, message protoreflect.MessageDescriptor) bool {
	if wireType != protowire.BytesType {
		return false
	}
	nested, consumed := protowire.ConsumeBytes(raw)
	return consumed >= 0 && strictDomainWire(nested, message)
}

func strictManagementField(field protoreflect.FieldDescriptor, fields, oneofs *uint64) bool {
	if !field.IsList() {
		mask := uint64(1) << field.Index()
		if *fields&mask != 0 {
			return false
		}
		*fields |= mask
	}
	if oneof := field.ContainingOneof(); oneof != nil && !oneof.IsSynthetic() {
		mask := uint64(1) << oneof.Index()
		if *oneofs&mask != 0 {
			return false
		}
		*oneofs |= mask
	}
	return true
}

// Call executes one unary operation and waits for its terminal status.
func (c *Client) Call(ctx context.Context, request *v1.Request) (*v1.Batch, error) {
	if request == nil || streamingRequest(request) {
		return nil, status(v1.Code_INVALID_ARGUMENT, "Call requires a unary request")
	}
	s, err := c.session.open(ctx, request)
	if err != nil {
		return nil, err
	}
	defer s.Close()
	batch, err := s.Recv(ctx)
	if err != nil {
		if errors.Is(err, io.EOF) {
			return nil, status(v1.Code_INTERNAL, "unary response contained no batch")
		}
		return nil, err
	}
	if _, err = s.Recv(ctx); !errors.Is(err, io.EOF) {
		if err == nil {
			err = invalid("multiple unary responses")
		}
		return nil, err
	}
	return batch, nil
}

// Watch starts a streaming request. Recv preserves batch order and sequence values.
func (c *Client) Watch(ctx context.Context, request *v1.Request) (*Stream, error) {
	if request == nil || !streamingRequest(request) {
		return nil, status(v1.Code_INVALID_ARGUMENT, "Watch requires a streaming request")
	}
	return c.session.open(ctx, request)
}

// maxCollectionPolicyResponseBytes bounds a policy result, matching the broker.
const maxCollectionPolicyResponseBytes = 512 << 10

// validCollectionPolicyBatch accepts any batch without a policy result, and
// a policy result whose records are only the capabilities of policy probes.
func validCollectionPolicyBatch(batch *v1.Batch, size int) bool {
	if batch.GetCollectionPolicy() == nil {
		return true
	}
	if size > maxCollectionPolicyResponseBytes {
		return false
	}
	for _, record := range batch.GetRecords() {
		if record.GetCapability() == nil || record.GetCapability().GetDescriptor_().GetId() != record.GetId() {
			return false
		}
	}
	return true
}
