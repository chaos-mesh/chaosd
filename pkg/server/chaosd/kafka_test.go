// Copyright 2022 Chaos Mesh Authors.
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
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	perr "github.com/pkg/errors"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/chaos-mesh/chaosd/pkg/core"
)

func TestKafkaFillConfig(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "server.properties")
	link := filepath.Join(dir, "active")
	const original = "# private\nlog.retention.bytes=12\n"
	require.NoError(t, os.WriteFile(target, []byte(original), 0600))
	require.NoError(t, os.Symlink(filepath.Base(target), link))
	require.NoError(t, os.WriteFile(target+".new", []byte("pending"), 0644))

	cmd := core.NewKafkaCommand()
	cmd.Action, cmd.ConfigFile, cmd.ReloadCommand = core.KafkaFillAction, link, "true"
	cmd.MaxBytes = 1024
	require.NoError(t, prepareKafkaFillConfig(cmd))

	// The active link can move while messages are being produced.
	require.NoError(t, os.Remove(link))
	require.NoError(t, os.Symlink(filepath.Base(target)+".new", link))
	require.NoError(t, setRetentionBytes(cmd))
	checkFile := func(recovered bool) {
		t.Helper()
		info, err := os.Stat(target)
		require.NoError(t, err)
		require.Equal(t, os.FileMode(0600), info.Mode().Perm())
		data, err := os.ReadFile(target)
		require.NoError(t, err)
		if recovered {
			require.Equal(t, original, string(data))
		} else {
			require.Contains(t, string(data), "1024")
		}
	}
	checkFile(false)
	got, err := os.Readlink(link)
	require.NoError(t, err)
	require.Equal(t, filepath.Base(target)+".new", got)

	// Recovery must still target the file that was changed if the link moves.
	require.NoError(t, os.Remove(link))
	require.NoError(t, os.Symlink("other", link))
	// The replacement file may have different permissions before recovery.
	require.NoError(t, os.Chmod(target, 0644))
	require.NoError(t, KafkaAttack.Recover(core.Experiment{RecoverCommand: cmd.RecoverData()}, Environment{}))
	checkFile(true)
	pending, err := os.ReadFile(target + ".new")
	require.NoError(t, err)
	require.Equal(t, "pending", string(pending))
	require.NoFileExists(t, filepath.Join(dir, "other"))
}

func TestKafkaFillRejectsRedirectedConfig(t *testing.T) {
	for _, tc := range []struct {
		name        string
		redirectDir bool
		missing     bool
	}{
		{name: "file"},
		{name: "directory", redirectDir: true},
		{name: "directory with missing file", redirectDir: true, missing: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, other := t.TempDir(), t.TempDir()
			file := filepath.Join(dir, "server.properties")
			dest := filepath.Join(other, "server.properties")
			require.NoError(t, os.WriteFile(file, []byte("log.retention.bytes=12\n"), 0600))
			cmd := core.NewKafkaCommand()
			cmd.Action, cmd.ConfigFile, cmd.ReloadCommand = core.KafkaFillAction, file, "true"
			cmd.MaxBytes = 1024
			require.NoError(t, prepareKafkaFillConfig(cmd))
			require.NoError(t, setRetentionBytes(cmd))

			if !tc.missing {
				require.NoError(t, os.WriteFile(dest, []byte("unrelated"), 0600))
			}
			require.NoError(t, os.Remove(file))
			if tc.redirectDir {
				require.NoError(t, os.Remove(dir))
				require.NoError(t, os.Symlink(other, dir))
			} else {
				require.NoError(t, os.Symlink(dest, file))
			}
			marker := filepath.Join(other, "reloaded")
			t.Setenv("RELOAD_MARKER", marker)
			cmd.ReloadCommand = `: > "$RELOAD_MARKER"`
			// Neither a pending write nor recovery may follow a redirected target.
			require.Error(t, setRetentionBytes(cmd))
			require.Error(t, KafkaAttack.Recover(core.Experiment{RecoverCommand: cmd.RecoverData()}, Environment{}))
			require.NoFileExists(t, marker)
			if tc.missing {
				require.NoFileExists(t, dest)
			} else {
				data, err := os.ReadFile(dest)
				require.NoError(t, err)
				require.Equal(t, "unrelated", string(data))
			}
		})
	}
}

func TestKafkaFillReloadFailure(t *testing.T) {
	cmd := core.NewKafkaCommand()
	cmd.Action, cmd.ConfigFile = core.KafkaFillAction, filepath.Join(t.TempDir(), "server.properties")
	const original = "log.retention.bytes=12\n"
	require.NoError(t, os.WriteFile(cmd.ConfigFile, []byte(original), 0600))
	require.NoError(t, os.Chmod(cmd.ConfigFile, 0640))
	cmd.ReloadCommand, cmd.MaxBytes = "exit 17", 1024
	require.NoError(t, prepareKafkaFillConfig(cmd))
	require.ErrorContains(t, setRetentionBytes(cmd), "exit status 17")
	info, err := os.Stat(cmd.ConfigFile)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0640), info.Mode().Perm())
	data, readErr := os.ReadFile(cmd.ConfigFile)
	require.NoError(t, readErr)
	require.Equal(t, original, string(data))
	require.Equal(t, original, cmd.OriginConfig)
}

type fakeFileInfo struct {
	mode os.FileMode
}

func (i *fakeFileInfo) Name() string {
	panic("unimplemented")
}

func (i *fakeFileInfo) Size() int64 {
	panic("unimplemented")
}

func (i *fakeFileInfo) Mode() os.FileMode {
	return i.mode
}

func (i *fakeFileInfo) ModTime() time.Time {
	panic("unimplemented")
}

func (i *fakeFileInfo) IsDir() bool {
	panic("unimplemented")
}

func (i *fakeFileInfo) Sys() any {
	panic("unimplemented")
}

type fakeFs map[string]*fakeFileInfo

func newFakeFs() fakeFs {
	return make(fakeFs)
}

func (f fakeFs) stat(path string) (fs.FileInfo, error) {
	info, ok := f[path]
	if !ok {
		return nil, perr.Errorf("fail to stat: %s", path)
	}
	return info, nil
}

func (f fakeFs) chmod(path string, mode os.FileMode) error {
	info, ok := f[path]
	if !ok {
		return perr.Errorf("fail to stat: %s", path)
	}
	info.mode = mode
	return nil
}

func (f fakeFs) clone() fakeFs {
	bak := newFakeFs()
	for p, i := range f {
		bak[p] = &fakeFileInfo{
			mode: i.mode,
		}
	}
	return bak
}

func (f fakeFs) equal(other fakeFs) bool {
	if len(f) != len(other) {
		return false
	}
	for p, info := range f {
		otherInfo, ok := other[p]
		if !ok || info.mode != otherInfo.mode {
			return false
		}
	}
	return true
}

func (f fakeFs) nonreadable() fakeFs {
	bak := f.clone()
	for _, i := range bak {
		i.mode &= ^os.FileMode(0444)
	}
	return bak
}

func (f fakeFs) nonwritable() fakeFs {
	bak := f.clone()
	for _, i := range bak {
		i.mode &= ^os.FileMode(0222)
	}
	return bak
}

func TestAttackIO(t *testing.T) {
	originFs := fakeFs{
		"/a": &fakeFileInfo{
			mode: os.FileMode(0777),
		},
		"/b": &fakeFileInfo{
			mode: os.FileMode(0700),
		},
		"/c": &fakeFileInfo{
			mode: os.FileMode(0070),
		},
		"/d": &fakeFileInfo{
			mode: os.FileMode(0007),
		},
		"/e": &fakeFileInfo{
			mode: os.FileMode(0123),
		},
		"/f": &fakeFileInfo{
			mode: os.FileMode(0124),
		},
		"/g": &fakeFileInfo{
			mode: os.FileMode(0247),
		},
	}

	assert.True(t, originFs.equal(originFs))
	assert.False(t, originFs.equal(originFs.nonreadable()))
	bakFs := originFs.clone()
	assert.True(t, originFs.equal(bakFs))

	attack := core.NewKafkaCommand()
	attack.NonReadable = true
	// make only "/a" non-readable
	err := attackIOPath(attack, "/a", bakFs.stat, bakFs.chmod)
	assert.Nil(t, err)
	assert.Equal(t, bakFs["/a"].Mode(), originFs.nonreadable()["/a"].Mode())

	// recover
	err = recoverIOPath("/a", uint32(originFs["/a"].Mode()), bakFs.chmod)
	assert.Nil(t, err)
	assert.True(t, bakFs.equal(originFs))

	// make all path non-readable
	for p := range bakFs {
		err := attackIOPath(attack, p, bakFs.stat, bakFs.chmod)
		assert.Nil(t, err)
	}
	assert.True(t, bakFs.equal(originFs.nonreadable()))

	// recover
	for p, mode := range attack.OriginModeOfFiles {
		err := recoverIOPath(p, mode, bakFs.chmod)
		assert.Nil(t, err)
	}
	assert.True(t, bakFs.equal(originFs))

	// make all path non-readable and non-writable
	attack.NonWritable = true
	for p := range bakFs {
		err := attackIOPath(attack, p, bakFs.stat, bakFs.chmod)
		assert.Nil(t, err)
	}
	assert.True(t, bakFs.equal(originFs.nonreadable().nonwritable()))

	// recover
	for p, mode := range attack.OriginModeOfFiles {
		err := recoverIOPath(p, mode, bakFs.chmod)
		assert.Nil(t, err)
	}
	assert.True(t, bakFs.equal(originFs))
}
