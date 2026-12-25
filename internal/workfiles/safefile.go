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

package workfiles

import (
	"errors"
	"io"
	"os"
	"path/filepath"
)

var ErrUnsafeWrite = errors.New("refusing to write outside the workbench or through a symlink")

// OpenWorkbenchFile opens rel (a slash-separated path below root) for writing
// without following a symlink that leaves the workbench. The workbench is
// writable by the coding assistant, so a generated symlink named AGENTS.md or
// upload/<file> must not turn a UI save into a write to ~/.ssh or a host .env.
//
// The parent directory is resolved and must stay inside the resolved root; the
// final component must not be a symlink, and the open itself refuses one
// (O_NOFOLLOW) so a link swapped in after the check is also rejected.
func OpenWorkbenchFile(root, rel string, flag int, perm os.FileMode) (*os.File, error) {
	resolvedRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, err
	}
	clean := filepath.Clean(filepath.FromSlash(rel))
	if clean == "." || filepath.IsAbs(clean) || filepath.VolumeName(clean) != "" {
		return nil, ErrUnsafeWrite
	}
	resolvedDir, err := filepath.EvalSymlinks(filepath.Join(resolvedRoot, filepath.Dir(clean)))
	if err != nil {
		return nil, err
	}
	if !withinRoot(resolvedRoot, resolvedDir) {
		return nil, ErrUnsafeWrite
	}
	target := filepath.Join(resolvedDir, filepath.Base(clean))
	if info, err := os.Lstat(target); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || info.IsDir() {
			return nil, ErrUnsafeWrite
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	return os.OpenFile(target, flag|noFollowFlag, perm)
}

// WriteWorkbenchFile replaces the content of rel below root, creating it when
// missing, under the same containment rules as OpenWorkbenchFile.
func WriteWorkbenchFile(root, rel string, data []byte, perm os.FileMode) error {
	file, err := OpenWorkbenchFile(root, rel, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, perm)
	if err != nil {
		return err
	}
	if _, err := file.Write(data); err != nil {
		file.Close()
		return err
	}
	return file.Close()
}

// ErrWorkbenchFileTooLarge is returned by ReadWorkbenchFile for a file over its
// limit; ErrWorkbenchNotRegular for a directory, FIFO or device.
var (
	ErrWorkbenchFileTooLarge = errors.New("file too large")
	ErrWorkbenchNotRegular   = errors.New("not a regular file")
)

// ReadWorkbenchFile is the read side of OpenWorkbenchFile, for content a
// handler returns to the browser: rel must resolve inside root, so a generated
// symlink named AGENTS.md or SKILL.md cannot turn a UI read into a disclosure of
// ~/.ssh or a host .env. Symlinks that stay inside are followed. The open goes
// through os.Root on the resolved root, as in serveFileContent, so a link
// swapped in after the check cannot leave it either. Only regular files of at
// most limit bytes are read; a missing file keeps os.IsNotExist.
func ReadWorkbenchFile(root, rel string, limit int64) ([]byte, error) {
	target, err := ResolveWorkbenchPath(root, rel)
	if err != nil {
		return nil, err
	}
	rootPath, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, err
	}
	inside, err := filepath.Rel(rootPath, target)
	if err != nil || !filepath.IsLocal(inside) {
		return nil, ErrInvalidPath
	}
	confined, err := os.OpenRoot(rootPath)
	if err != nil {
		return nil, err
	}
	defer confined.Close()
	file, err := confined.OpenFile(inside, os.O_RDONLY|nonBlockFlag, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, ErrWorkbenchNotRegular
	}
	if info.Size() > limit {
		return nil, ErrWorkbenchFileTooLarge
	}
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, ErrWorkbenchFileTooLarge
	}
	return data, nil
}

// WriteFileNoFollow is WriteWorkbenchFile for a file that sits directly in its
// workbench directory (.env, AGENTS.md, .gitignore, ...): the containing
// directory is the root, so only the final component can be a planted link.
func WriteFileNoFollow(path string, data []byte, perm os.FileMode) error {
	return WriteWorkbenchFile(filepath.Dir(path), filepath.Base(path), data, perm)
}
