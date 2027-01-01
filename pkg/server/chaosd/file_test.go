// Copyright 2026 Chaos Mesh Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// See the License for the specific language governing permissions and
// limitations under the License.

package chaosd

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/chaos-mesh/chaosd/pkg/core"
)

func requireFileContent(t *testing.T, path, want string) {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, want, string(data))
}

func TestFileCreateAndDelete(t *testing.T) {
	s := newRunTestServer(t)
	dir := filepath.Join(t.TempDir(), "new dir")
	path := filepath.Join(dir, "a file")
	cmd := core.NewFileCommand()
	cmd.Action, cmd.DirName = core.FileCreateAction, filepath.Join(dir, "child")
	require.Error(t, FileAttack.Attack(cmd, Environment{})) // No implicit parent creation.
	cmd.DirName = dir
	createDir, err := s.ExecuteAttack(FileAttack, cmd, core.CommandMode)
	require.NoError(t, err)
	require.DirExists(t, dir)

	require.NoError(t, os.WriteFile(path, []byte("old"), 0600))
	cmd.DirName, cmd.FileName = "", path
	createFile, err := s.ExecuteAttack(FileAttack, cmd, core.CommandMode)
	require.NoError(t, err)
	requireFileContent(t, path, "")
	require.Error(t, s.RecoverAttack(createDir)) // Never remove a non-empty directory.

	require.NoError(t, os.WriteFile(path, []byte("kept"), 0600))
	cmd.Action = core.FileDeleteAction
	deleteFile, err := s.ExecuteAttack(FileAttack, cmd, core.CommandMode)
	require.NoError(t, err)
	require.NoFileExists(t, path)
	requireFileContent(t, path+"."+deleteFile, "kept")
	require.NoError(t, s.RecoverAttack(deleteFile))

	cmd.FileName, cmd.DirName = "", dir
	deleteDir, err := s.ExecuteAttack(FileAttack, cmd, core.CommandMode)
	require.NoError(t, err)
	require.NoDirExists(t, dir)
	require.NoError(t, s.RecoverAttack(deleteDir))
	requireFileContent(t, path, "kept")
	require.NoError(t, s.RecoverAttack(createFile))
	require.NoFileExists(t, path)
	require.NoError(t, s.RecoverAttack(createDir))
	require.NoDirExists(t, dir)
}

func TestFileModifyPrivilege(t *testing.T) {
	s := newRunTestServer(t)
	cmd := core.NewFileCommand()
	cmd.Action, cmd.FileName = core.FileModifyPrivilegeAction, filepath.Join(t.TempDir(), "mode file")
	require.NoError(t, os.WriteFile(cmd.FileName, nil, 0600))
	cmd.Privilege = 688
	require.Error(t, cmd.Validate())
	cmd.Privilege = 755
	require.NoError(t, cmd.Validate())

	for _, tc := range []struct {
		mode   os.FileMode
		digits int
	}{{0640, 640}, {0, 0}, {os.ModeSticky | 0600, 1600}} {
		require.NoError(t, os.Chmod(cmd.FileName, tc.mode))
		uid, err := s.ExecuteAttack(FileAttack, cmd, core.ServerMode)
		require.NoError(t, err)
		require.Equal(t, tc.digits, cmd.OriginPrivilege)
		info, err := os.Stat(cmd.FileName)
		require.NoError(t, err)
		require.Equal(t, os.FileMode(0755), info.Mode())
		require.NoError(t, s.RecoverAttack(uid))
		info, err = os.Stat(cmd.FileName)
		require.NoError(t, err)
		require.Equal(t, tc.mode, info.Mode())
	}

	target := filepath.Join(t.TempDir(), "target")
	link := filepath.Join(filepath.Dir(target), "link")
	require.NoError(t, os.WriteFile(target, []byte("secret"), 0600))
	require.NoError(t, os.Symlink(target, link))
	cmd.FileName = link
	uid, err := s.ExecuteAttack(FileAttack, cmd, core.ServerMode)
	require.NoError(t, err)
	require.Equal(t, 600, cmd.OriginPrivilege)
	require.NoError(t, s.RecoverAttack(uid))
	info, err := os.Stat(target)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0600), info.Mode().Perm())
}

func TestFileRenameAndAppend(t *testing.T) {
	s := newRunTestServer(t)
	dir := t.TempDir()
	cmd := core.NewFileCommand()
	cmd.Action = core.FileRenameAction
	cmd.SourceFile, cmd.DestFile = filepath.Join(dir, "source"), filepath.Join(dir, "renamed")
	require.NoError(t, os.WriteFile(cmd.SourceFile, []byte("original"), 0600))
	rename, err := s.ExecuteAttack(FileAttack, cmd, core.CommandMode)
	require.NoError(t, err)
	require.NoFileExists(t, cmd.SourceFile)
	requireFileContent(t, cmd.DestFile, "original")

	cmd.Action, cmd.Data, cmd.Count = core.FileAppendAction, "a $value", 2
	for _, path := range []string{dir, cmd.SourceFile} {
		cmd.FileName = path
		require.Error(t, FileAttack.Attack(cmd, Environment{}))
	}
	require.NoFileExists(t, cmd.SourceFile)
	cmd.FileName = cmd.DestFile
	uid, err := s.ExecuteAttack(FileAttack, cmd, core.CommandMode)
	require.NoError(t, err)
	backup := cmd.FileName + "." + uid
	requireFileContent(t, backup, "original")
	requireFileContent(t, cmd.FileName, "originala $value\na $value\n")
	require.NoError(t, s.RecoverAttack(uid))
	require.NoFileExists(t, backup)
	info, err := os.Stat(cmd.DestFile)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0600), info.Mode().Perm())
	require.NoError(t, s.RecoverAttack(rename))
	requireFileContent(t, cmd.SourceFile, "original")
}

func TestFileAppendSymlinkAndFailureCleanup(t *testing.T) {
	s := newRunTestServer(t)
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	link := filepath.Join(dir, "link")
	require.NoError(t, os.WriteFile(target, []byte("original"), 0640))
	require.NoError(t, os.Symlink(target, link))

	cmd := core.NewFileCommand()
	cmd.Action, cmd.FileName, cmd.Data, cmd.Count = core.FileAppendAction, link, "added", 1
	uid, err := s.ExecuteAttack(FileAttack, cmd, core.CommandMode)
	require.NoError(t, err)
	requireFileContent(t, target, "originaladded\n")
	require.NoError(t, s.RecoverAttack(uid))

	linkInfo, err := os.Lstat(link)
	require.NoError(t, err)
	require.NotZero(t, linkInfo.Mode()&os.ModeSymlink)
	requireFileContent(t, target, "original")
	targetInfo, err := os.Stat(target)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0640), targetInfo.Mode().Perm())

	// Resolving parent-directory symlinks keeps recovery targeting the original file even if the link moves.
	v1, v2 := filepath.Join(dir, "v1"), filepath.Join(dir, "v2")
	require.NoError(t, os.Mkdir(v1, 0700))
	require.NoError(t, os.Mkdir(v2, 0700))
	v1File := filepath.Join(v1, "data")
	require.NoError(t, os.WriteFile(v1File, []byte("v1"), 0600))
	current := filepath.Join(dir, "current")
	require.NoError(t, os.Symlink(v1, current))
	parentCmd := core.NewFileCommand()
	parentCmd.Action, parentCmd.FileName, parentCmd.Data, parentCmd.Count = core.FileAppendAction, filepath.Join(current, "data"), "extra", 1
	parentUID, err := s.ExecuteAttack(FileAttack, parentCmd, core.CommandMode)
	require.NoError(t, err)
	require.NoError(t, os.Remove(current))
	require.NoError(t, os.Symlink(v2, current))
	require.NoError(t, s.RecoverAttack(parentUID))
	requireFileContent(t, v1File, "v1")

	// Opening a running executable for writing fails with ETXTBSY even as root.
	busy := filepath.Join(dir, "busy")
	sleepData, err := os.ReadFile("/bin/sleep")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(busy, sleepData, 0700))
	proc := exec.Command(busy, "10")
	require.NoError(t, proc.Start())
	t.Cleanup(func() {
		_ = proc.Process.Kill()
		_ = proc.Wait()
	})
	failCmd := core.NewFileCommand()
	failCmd.Action, failCmd.FileName, failCmd.Data, failCmd.Count = core.FileAppendAction, busy, "x", 1
	require.Error(t, FileAttack.Attack(failCmd, Environment{AttackUid: "fail-uid"}))
	require.NoFileExists(t, busy+".fail-uid")
}

func TestFileReplace(t *testing.T) {
	s := newRunTestServer(t)
	cmd := core.NewFileCommand()
	cmd.Action, cmd.FileName = core.FileReplaceAction, filepath.Join(t.TempDir(), "replace file")
	const original = "old\nold old\n"
	require.NoError(t, os.WriteFile(cmd.FileName, []byte(original), 0600))
	cmd.OriginStr, cmd.DestStr = "old", "new"
	for line, want := range map[int]string{0: "new\nnew new\n", 2: "old\nnew new\n", 3: original} {
		cmd.Line = line
		uid, err := s.ExecuteAttack(FileAttack, cmd, core.CommandMode)
		require.NoError(t, err)
		requireFileContent(t, cmd.FileName, want)
		require.NoError(t, s.RecoverAttack(uid))
		requireFileContent(t, cmd.FileName, original)
	}
	cmd.Line, cmd.OriginStr, cmd.DestStr = 1, "o.d", "[&]"
	require.NoError(t, FileAttack.Attack(cmd, Environment{}))
	requireFileContent(t, cmd.FileName, "[old]\nold old\n")
	cmd.OriginStr = "["
	require.Error(t, FileAttack.Attack(cmd, Environment{}))
}
