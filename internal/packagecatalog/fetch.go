package packagecatalog

import (
	"compress/gzip"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"time"
)

const (
	connectTimeout       = 10 * time.Second
	headerTimeout        = 15 * time.Second
	idleTimeout          = 30 * time.Second
	maxHeaderBytes       = 32 << 10
	maxValidatorBytes    = 1024
	maxModifiedBytes     = 128
	maxSourceConnections = 2
)

type sourceLoad struct {
	entries         []*Entry
	digest          string
	etag            string
	lastModified    string
	decodedBytes    int64
	projectionBytes int64
	origin          bool
	notModified     bool
}

func catalogueTransport() *http.Transport {
	return &http.Transport{
		// Deliberately do not clone DefaultTransport: its environment proxy is authority.
		Proxy:                  nil,
		DialContext:            (&net.Dialer{Timeout: connectTimeout, KeepAlive: idleTimeout}).DialContext,
		TLSClientConfig:        &tls.Config{MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout:    connectTimeout,
		ResponseHeaderTimeout:  headerTimeout,
		IdleConnTimeout:        idleTimeout,
		MaxIdleConns:           maxSourceConnections,
		MaxIdleConnsPerHost:    maxSourceConnections,
		MaxConnsPerHost:        maxSourceConnections,
		MaxResponseHeaderBytes: maxHeaderBytes,
		DisableCompression:     true,
		ForceAttemptHTTP2:      true,
	}
}

func (s *Service) fetch(ctx context.Context, kind Kind, validator cacheValidator) (sourceLoad, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, sourceURL(kind), nil)
	if err != nil {
		return sourceLoad{}, ErrSource
	}
	request.Header.Set("Accept", "application/json")
	request.Header.Set("Accept-Encoding", "gzip")
	if validator.etag != "" {
		request.Header.Set("If-None-Match", validator.etag)
	} else if validator.lastModified != "" {
		request.Header.Set("If-Modified-Since", validator.lastModified)
	}
	response, err := s.client.Do(request)
	if err != nil {
		return sourceLoad{}, sourceError(ctx, err)
	}
	defer func() { _ = response.Body.Close() }()
	origin := s.verifyTLS && response.TLS != nil && response.TLS.HandshakeComplete &&
		len(response.TLS.VerifiedChains) != 0
	if s.verifyTLS && !origin {
		return sourceLoad{}, ErrSource
	}
	if response.StatusCode == http.StatusNotModified {
		return validateNotModified(response, validator, origin)
	}
	if response.ContentLength > maxDecodedBytes {
		return sourceLoad{}, ErrLimit
	}
	if response.StatusCode != http.StatusOK {
		return sourceLoad{}, ErrSource
	}
	loaded, err := readSource(ctx, response, kind)
	if err != nil {
		return sourceLoad{}, sourceError(ctx, err)
	}
	loaded.origin = origin
	loaded.etag = validValidator(response.Header.Get("ETag"), maxValidatorBytes)
	modified := validValidator(response.Header.Get("Last-Modified"), maxModifiedBytes)
	if _, err = http.ParseTime(modified); err == nil {
		loaded.lastModified = modified
	}
	return loaded, nil
}

func readSource(ctx context.Context, response *http.Response, kind Kind) (sourceLoad, error) {
	wire := &budgetReader{reader: &contextReader{ctx: ctx, reader: response.Body}, remaining: maxDecodedBytes}
	var decoded io.Reader = wire
	switch strings.ToLower(strings.TrimSpace(response.Header.Get("Content-Encoding"))) {
	case "", "identity":
	case "gzip":
		compressed, err := gzip.NewReader(wire)
		if err != nil {
			return sourceLoad{}, err
		}
		defer func() { _ = compressed.Close() }()
		decoded = compressed
	default:
		return sourceLoad{}, ErrSource
	}
	digest := sha256.New()
	bounded := &budgetReader{reader: &contextReader{ctx: ctx, reader: decoded}, remaining: maxDecodedBytes}
	guarded := &tokenGuard{reader: io.TeeReader(bounded, digest)}
	entries, projectionBytes, err := parseEntries(guarded, kind)
	if err != nil {
		return sourceLoad{}, err
	}
	return sourceLoad{
		entries:         entries,
		digest:          hex.EncodeToString(digest.Sum(nil)),
		decodedBytes:    maxDecodedBytes - bounded.remaining,
		projectionBytes: projectionBytes,
	}, nil
}

func validateNotModified(response *http.Response, validator cacheValidator, origin bool) (sourceLoad, error) {
	if validator.generation == "" || (validator.etag == "" && validator.lastModified == "") {
		return sourceLoad{}, ErrNotModified
	}
	etag := response.Header.Get("ETag")
	if etag != "" && (validator.etag == "" || etag != validator.etag) {
		return sourceLoad{}, ErrNotModified
	}
	modified := response.Header.Get("Last-Modified")
	if validator.etag == "" && modified != "" && modified != validator.lastModified {
		return sourceLoad{}, ErrNotModified
	}
	return sourceLoad{notModified: true, origin: origin}, nil
}

func validValidator(value string, limit int) string {
	if len(value) > limit {
		return ""
	}
	for _, character := range value {
		if character < ' ' || character > '~' {
			return ""
		}
	}
	return strings.Clone(value)
}

func sourceError(ctx context.Context, err error) error {
	if contextError := ctx.Err(); contextError != nil {
		return contextError
	}
	if errors.Is(err, ErrLimit) {
		return ErrLimit
	}
	return ErrSource
}
