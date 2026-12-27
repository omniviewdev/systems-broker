// Package policy validates collection policies and maps local source responses
// to typed records. It performs no I/O: callers supply source exchanges through
// [Sources]. The broker and offline tools share this package, so a policy that
// passes offline validation passes the same checks in the broker.
package policy

import "time"

// Document identity accepted by this engine.
const (
	// APIVersion is the only accepted apiVersion.
	APIVersion = "broker.omniview.dev/v1alpha1"
	// Kind is the only accepted kind.
	Kind = "CollectionPolicy"
)

// Engine limits. A policy may lower them, never raise them.
const (
	// MaxDocumentBytes caps the canonical protobuf bytes of one policy.
	MaxDocumentBytes = 256 << 10
	// MaxSources caps sources per policy.
	MaxSources = 8
	// MaxRequests caps requests per policy.
	MaxRequests = 16
	// MaxRecordTypes caps record types per policy.
	MaxRecordTypes = 16
	// MaxFields caps fields per record type.
	MaxFields = 64
	// MaxGlobsPerSource caps instance globs per source.
	MaxGlobsPerSource = 8
	// MaxOwners caps owners per source.
	MaxOwners = 8
	// MaxInstances caps instances per source and collection.
	MaxInstances = 512
	// DefaultMaxInstances applies when a source sets none.
	DefaultMaxInstances = 128
	// MaxConcurrency caps parallel instances per source.
	MaxConcurrency = 8
	// MaxRecords caps records per collection, equal to the runtime cap.
	MaxRecords = 65536
	// MaxCollectionBytes caps encoded record bytes per collection, equal to the runtime cap.
	MaxCollectionBytes = 8 << 20
	// MaxIdentityBytes caps a record ID, proven statically from field bounds.
	MaxIdentityBytes = 1024
	// MaxBindings caps bindings in one foreach or join index path.
	MaxBindings = 3
	// MaxPathBytes caps the text of one path.
	MaxPathBytes = 256
	// MaxPathSegments caps the segments of one path.
	MaxPathSegments = 16
	// MaxDescriptionBytes caps description texts.
	MaxDescriptionBytes = 512
	// MaxStringLength caps max_length of string fields.
	MaxStringLength = 4096
	// MaxEnumValues caps the values of one enum field.
	MaxEnumValues = 64
	// MaxDisplayTextBytes caps display labels and titles.
	MaxDisplayTextBytes = 64
	// MaxResponseNodes caps the JSON values of one parsed response.
	MaxResponseNodes = 1 << 20
	// MaxResponseDepth caps the nesting of one parsed response.
	MaxResponseDepth = 64
	// MaxLimitations caps distinct limitations reported per collection.
	MaxLimitations = 256
	// MaxInterval caps every period in a policy.
	MaxInterval = 24 * time.Hour
	// MaxConnectTimeout caps the connect timeout.
	MaxConnectTimeout = time.Second
	// MaxRequestTimeout caps the request timeout; the runtime collection deadline is 5 s.
	MaxRequestTimeout = 5 * time.Second
	// MaxHold caps the connection lifetime per poll.
	MaxHold = 5 * time.Second
	// MaxArgBytes caps one catalog argument string.
	MaxArgBytes = 128
	// DefaultMemory is the memory budget of a collection that shares none.
	DefaultMemory = 128 << 20
	// MaxWork caps the work of one collection over all its instances: every
	// inspected response node and every hashed, decoded or compared byte.
	MaxWork = 1 << 27
)

// Defaults applied when a policy leaves a value out.
const (
	defaultConnectTimeout   = 250 * time.Millisecond
	defaultRequestTimeout   = 2 * time.Second
	defaultResponseBytes    = 1 << 20
	defaultConcurrency      = 1
	maxNameBytes            = 63
	maxSourceNameBytes      = 32
	lifetimeTokenBytes      = 20
	maxUintDigits           = 20
	escapedByteWidth        = 3
	maxProtoFieldNumber     = 536870911
	firstReservedFieldID    = 19000
	lastReservedFieldID     = 19999
	hashHexDigits           = 16
	kibibyte                = 1 << 10
	mebibyte                = 1 << 20
	maxSocketResponseBytes  = 8 * mebibyte
	maxFileResponseBytes    = mebibyte
	socketMinInterval       = 5 * time.Second
	maxMetadataVersionBytes = 64
	nodeBytes               = 32   // memory of one parsed JSON value; see jsonNode
	entryBytes              = 64   // memory of one map entry beside its key bytes
	workChunk               = 4096 // work units between budget and context checks
	maxNumberSpan           = 128  // raw bytes of a value a numeric transform reads
	escapedCharBytes        = 6    // a \uXXXX escape decodes to at least one byte
)
