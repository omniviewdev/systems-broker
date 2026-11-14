package filesystem

import (
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

type pendingEntry struct {
	entry *v1.FilesystemEntry
	ready bool
	size  int
}

type directoryCursor struct {
	root            *heldRoot
	components      [][]byte
	childPath       [][]byte
	limit           int
	includeMetadata bool
	directory       nativeDirectory
	pending         [nativeBatchLimit]pendingEntry
	pendingStart    int
	pendingCount    int
	token           string
	lastUsed        time.Time
	nativeEnd       bool
	busy            bool
	closing         bool
}

func (s *Service) newCursor(operation *preparedOperation) (*directoryCursor, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, extension.Status(v1.Code_CANCELLED, "filesystem service is closed")
	}
	if len(s.cursors) >= s.maxCursors || s.descriptors+nativeCursorDescriptors > s.descriptorLimit {
		return nil, extension.Status(v1.Code_RESOURCE_EXHAUSTED, "filesystem cursor or descriptor budget is exhausted")
	}
	cursor := &directoryCursor{
		root: operation.root, components: operation.components, limit: operation.limit,
		includeMetadata: operation.includeMetadata, busy: true,
		childPath: make([][]byte, len(operation.components)+1),
	}
	copy(cursor.childPath, operation.components)
	s.cursors[cursor] = struct{}{}
	s.descriptors += nativeCursorDescriptors
	return cursor, nil
}

func (s *Service) acquireCursor(operation *preparedOperation, checkQuery bool) (*directoryCursor, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cursor := s.tokens[operation.cursor]
	if cursor == nil || cursor.busy || cursor.root != operation.root {
		return nil, cursorResync()
	}
	if checkQuery && (cursor.limit != operation.limit || cursor.includeMetadata != operation.includeMetadata ||
		!sameComponents(cursor.components, operation.components)) {
		return nil, cursorResync()
	}
	delete(s.tokens, operation.cursor)
	cursor.busy = true
	if time.Since(cursor.lastUsed) >= s.cursorIdle {
		return cursor, cursorResync()
	}
	return cursor, nil
}

func (s *Service) reserveCursorToken(cursor *directoryCursor) (string, error) {
	for {
		token, err := newOpaqueToken()
		if err != nil {
			return "", err
		}
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			return "", extension.Status(v1.Code_CANCELLED, "filesystem service is closed")
		}
		if token != cursor.token && s.tokens[token] == nil {
			cursor.token = token
			s.tokens[token] = cursor
			s.mu.Unlock()
			return token, nil
		}
		s.mu.Unlock()
	}
}

func (s *Service) finishCursor(outcome operationResult, accepted bool, decided chan<- bool) {
	cursor := outcome.cursor
	if cursor == nil {
		decided <- accepted && outcome.err == nil
		return
	}
	s.mu.Lock()
	if accepted && outcome.err == nil && !outcome.end && !s.closed {
		cursor.lastUsed = time.Now()
		cursor.busy = false
		s.mu.Unlock()
		decided <- true
		return
	}
	s.removeCursorTokenLocked(cursor)
	s.mu.Unlock()
	decided <- false
	s.rememberCloseError(s.closeCursor(cursor))
}

func (s *Service) closeCursor(cursor *directoryCursor) error {
	s.mu.Lock()
	if cursor.closing {
		s.mu.Unlock()
		return nil
	}
	cursor.closing = true
	s.removeCursorTokenLocked(cursor)
	directory := cursor.directory
	cursor.directory = nil
	s.mu.Unlock()
	var err error
	if directory != nil {
		err = safeNativeError(directory.Close(), "close cursor")
	}
	clear(cursor.pending[:])
	cursor.pendingStart = 0
	cursor.pendingCount = 0
	s.mu.Lock()
	delete(s.cursors, cursor)
	s.descriptors -= nativeCursorDescriptors
	s.mu.Unlock()
	return err
}

func (s *Service) removeCursorTokenLocked(cursor *directoryCursor) {
	if s.tokens[cursor.token] == cursor {
		delete(s.tokens, cursor.token)
	}
}

func (s *Service) closeContinuation(operation *preparedOperation) operationResult {
	cursor, err := s.acquireCursor(operation, false)
	if err != nil {
		return operationResult{cursor: cursor, err: err}
	}
	if err = s.closeCursor(cursor); err != nil {
		s.rememberCloseError(err)
		return operationResult{err: err}
	}
	return operationResult{result: &v1.FilesystemResult{
		Result: &v1.FilesystemResult_Close{Close: &v1.FilesystemCloseResult{}},
	}}
}

func (s *Service) maintain() {
	ticker := time.NewTicker(cursorSweepInterval)
	defer ticker.Stop()
	for {
		select {
		case now := <-ticker.C:
			s.expireCursors(now)
		case <-s.ctx.Done():
			s.rememberCloseError(s.Close())
			return
		}
	}
}

func (s *Service) expireCursors(now time.Time) {
	s.mu.Lock()
	var expired [nativeWorkerLimit]*directoryCursor
	count := 0
	for cursor := range s.cursors {
		if cursor.busy || now.Sub(cursor.lastUsed) < s.cursorIdle {
			continue
		}
		if err := s.admitLocked(); err != nil {
			break
		}
		cursor.busy = true
		delete(s.tokens, cursor.token)
		expired[count] = cursor
		count++
	}
	s.mu.Unlock()
	for _, cursor := range expired[:count] {
		go func() {
			defer s.releaseWorker()
			s.rememberCloseError(s.closeCursor(cursor))
		}()
	}
}
