//go:build darwin || linux

package packageowner

import (
	"path/filepath"
	"strings"
)

func transportWorkerPathFits(path string, limit int, reserveWorker bool) bool {
	if len(path) > limit {
		return false
	}
	return !reserveWorker ||
		len(strings.TrimSuffix(filepath.Dir(path), string(filepath.Separator)))+1+transportWorkerNameBytes <= limit
}
