// Copyright 2025-2026 Nuvolaris Inc
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published
// by the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// This program is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU Affero General Public License for more details.
//
// You should have received a copy of the GNU Affero General Public License
// along with this program.  If not, see <https://www.gnu.org/licenses/>.

// Package runtimelog keeps the rotating log files of the running applications.
package runtimelog

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/trustant/trustant/internal/apprepo"
)

const opsDevelLogMaxBytes int64 = 1024 * 1024

var RootOverride string

// OpsDevelPath keeps watcher diagnostics outside the model-editable
// workbench. WHY: Pi needs authoritative deployment evidence, while application
// code must not be able to forge or delete the host-owned log it consumes.
func OpsDevelPath(app string) (string, error) {
	if !apprepo.NamePattern.MatchString(app) {
		return "", fmt.Errorf("invalid application name for watcher log: %q", app)
	}
	root := RootOverride
	if root == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("failed to resolve home for watcher log: %w", err)
		}
		root = filepath.Join(home, ".config", "trustant", "runtime")
	}
	return filepath.Join(root, app, "ops-ide-devel.log"), nil
}

// RemoveDir deletes the host-owned runtime directory of one app
// (watcher log and its rotation). WHY: it lives outside the workbench, so
// removing the workbench on app deletion would otherwise leave it behind.
func RemoveDir(app string) error {
	logPath, err := OpsDevelPath(app)
	if err != nil {
		return err
	}
	return os.RemoveAll(filepath.Dir(logPath))
}

type rotatingRuntimeLog struct {
	mu       sync.Mutex
	path     string
	file     *os.File
	size     int64
	maxBytes int64
	closed   bool
}

// OpenRotating creates a private two-generation log. WHY: ops ide
// devel is intentionally long-lived, so a plain append-only file would turn
// observability into an unbounded disk-growth failure.
func OpenRotating(path string) (*rotatingRuntimeLog, error) {
	directory := filepath.Dir(path)
	if err := os.MkdirAll(directory, 0700); err != nil {
		return nil, fmt.Errorf("failed to create watcher log directory: %w", err)
	}
	// WHY: MkdirAll preserves an existing directory's permissions. Tighten an
	// older or manually-created path before writing diagnostics that may contain
	// backend details.
	if err := os.Chmod(directory, 0700); err != nil {
		return nil, fmt.Errorf("failed to protect watcher log directory: %w", err)
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return nil, fmt.Errorf("failed to open watcher log: %w", err)
	}
	if err := file.Chmod(0600); err != nil {
		file.Close()
		return nil, fmt.Errorf("failed to protect watcher log: %w", err)
	}
	info, err := file.Stat()
	if err != nil {
		file.Close()
		return nil, fmt.Errorf("failed to inspect watcher log: %w", err)
	}
	writer := &rotatingRuntimeLog{
		path:     path,
		file:     file,
		size:     info.Size(),
		maxBytes: opsDevelLogMaxBytes,
	}
	if writer.size >= writer.maxBytes {
		if err := writer.rotateLocked(); err != nil {
			file.Close()
			return nil, err
		}
	}
	return writer, nil
}

func (writer *rotatingRuntimeLog) Write(data []byte) (int, error) {
	writer.mu.Lock()
	defer writer.mu.Unlock()

	if writer.closed {
		return 0, os.ErrClosed
	}
	// A rotation that failed after closing the old file leaves none: try to
	// open the log again rather than write to a closed handle forever.
	if writer.file == nil {
		if err := writer.reopenLocked(); err != nil {
			return 0, err
		}
	}
	originalLength := len(data)
	if int64(len(data)) > writer.maxBytes {
		data = data[len(data)-int(writer.maxBytes):]
	}
	if writer.size+int64(len(data)) > writer.maxBytes {
		if err := writer.rotateLocked(); err != nil {
			return 0, err
		}
	}
	written, err := writer.file.Write(data)
	writer.size += int64(written)
	if err != nil {
		return written, err
	}
	// io.Writer callers expect the input length even when an oversized single
	// write was deliberately reduced to its most recent bounded tail.
	return originalLength, nil
}

func (writer *rotatingRuntimeLog) rotateLocked() error {
	if writer.file != nil {
		err := writer.file.Close()
		// Closed either way: the field must not keep a dead handle.
		writer.file = nil
		if err != nil {
			return fmt.Errorf("failed to close watcher log before rotation: %w", err)
		}
	}
	previous := writer.path + ".1"
	if err := os.Remove(previous); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("failed to remove previous watcher log: %w", err)
	}
	if err := os.Rename(writer.path, previous); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("failed to rotate watcher log: %w", err)
	}
	file, err := os.OpenFile(writer.path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		return fmt.Errorf("failed to create rotated watcher log: %w", err)
	}
	writer.file = file
	writer.size = 0
	return nil
}

// reopenLocked opens the current generation for appending after a failed
// rotation left no file open.
func (writer *rotatingRuntimeLog) reopenLocked() error {
	file, err := os.OpenFile(writer.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return fmt.Errorf("failed to reopen watcher log: %w", err)
	}
	info, err := file.Stat()
	if err != nil {
		file.Close()
		return fmt.Errorf("failed to inspect watcher log: %w", err)
	}
	writer.file = file
	writer.size = info.Size()
	return nil
}

func (writer *rotatingRuntimeLog) Close() error {
	writer.mu.Lock()
	defer writer.mu.Unlock()
	writer.closed = true
	if writer.file == nil {
		return nil
	}
	err := writer.file.Close()
	writer.file = nil
	return err
}
