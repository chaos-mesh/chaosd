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
	"cmp"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"syscall"

	"github.com/pingcap/errors"

	"github.com/chaos-mesh/chaosd/pkg/core"
)

type fileAttack struct{}

var FileAttack AttackType = fileAttack{}

func (fileAttack) Attack(options core.AttackConfig, env Environment) error {
	attack := options.(*core.FileCommand)
	path := cmp.Or(attack.FileName, attack.DirName)

	var err error
	switch attack.Action {
	case core.FileCreateAction:
		if attack.DirName != "" {
			err = os.Mkdir(attack.DirName, os.ModePerm)
		} else {
			var f *os.File
			if f, err = os.Create(path); err == nil {
				err = f.Close()
			}
		}
	case core.FileModifyPrivilegeAction:
		err = modifyFilePrivilege(attack)
	case core.FileDeleteAction:
		// Keep the file or directory for recovery.
		err = os.Rename(path, getBackupName(path, env.AttackUid))
	case core.FileRenameAction:
		err = os.Rename(attack.SourceFile, attack.DestFile)
	case core.FileAppendAction:
		if err = copyFile(path, getBackupName(path, env.AttackUid)); err == nil {
			err = appendFile(path, attack.Data, attack.Count)
		}
	case core.FileReplaceAction:
		err = replaceFile(path, attack.OriginStr, attack.DestStr, attack.Line)
	}
	return errors.WithStack(err)
}

func (fileAttack) Recover(exp core.Experiment, env Environment) error {
	config, err := exp.GetRequestCommand()
	if err != nil {
		return err
	}
	attack := config.(*core.FileCommand)
	path := cmp.Or(attack.FileName, attack.DirName)

	switch attack.Action {
	case core.FileCreateAction:
		err = os.Remove(path)
	case core.FileModifyPrivilegeAction:
		err = chmodFile(path, attack.OriginPrivilege)
	case core.FileDeleteAction, core.FileAppendAction:
		err = os.Rename(getBackupName(path, env.AttackUid), path)
	case core.FileRenameAction:
		err = os.Rename(attack.DestFile, attack.SourceFile)
	case core.FileReplaceAction:
		// Reverse substitution also replaces pre-existing matches of DestStr.
		err = replaceFile(path, attack.DestStr, attack.OriginStr, attack.Line)
	}
	return errors.WithStack(err)
}

func modifyFilePrivilege(attack *core.FileCommand) error {
	// Match stat -c %a, including special bits and the stored decimal digits.
	info, err := os.Lstat(attack.FileName)
	if err != nil {
		return err
	}
	mode := info.Sys().(*syscall.Stat_t).Mode & 07777
	attack.OriginPrivilege, err = strconv.Atoi(fmt.Sprintf("%o", mode))
	if err != nil {
		return err
	}
	return chmodFile(attack.FileName, int(attack.Privilege))
}

func chmodFile(path string, privilege int) error {
	// Keep chmod's numeric mode semantics, including set-ID bits on directories.
	output, err := exec.Command("chmod", "--", strconv.Itoa(privilege), path).CombinedOutput()
	if err != nil {
		return errors.Annotate(err, string(output))
	}
	return nil
}

func copyFile(path, backup string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", path)
	}

	source, err := os.Open(path)
	if err != nil {
		return err
	}
	defer source.Close()

	dest, err := os.Create(backup)
	if err != nil {
		return err
	}
	if _, err := io.Copy(dest, source); err != nil {
		dest.Close()
		return err
	}
	return dest.Close()
}

func appendFile(path, data string, count int) error {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
	if err != nil {
		return err
	}
	for range count {
		if _, err := fmt.Fprintln(f, data); err != nil {
			f.Close()
			return err
		}
	}
	return f.Close()
}

func replaceFile(path, origin, dest string, line int) error {
	// The CLI accepts sed basic regular expressions and replacement syntax.
	expr := fmt.Sprintf("s/%s/%s/g", origin, dest)
	if line != 0 {
		expr = strconv.Itoa(line) + " " + expr
	}
	args := []string{"-i"}
	if runtime.GOOS == "darwin" {
		args = append(args, "") // BSD sed requires an explicit backup suffix.
	}
	output, err := exec.Command("sed", append(args, "-e", expr, "--", path)...).CombinedOutput()
	if err != nil {
		return errors.Annotate(err, string(output))
	}
	return nil
}

func getBackupName(source, uid string) string {
	return source + "." + uid
}
