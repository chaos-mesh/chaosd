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
	"bytes"
	"net"
	"os"
	"slices"
	"strings"
	"syscall"
)

// mapHosts removes the requested name from every address before adding its
// new mapping. Other names on a shared line keep their original address.
func mapHosts(content []byte, domain, ip string) []byte {
	var out bytes.Buffer
	for line := range strings.Lines(string(content)) {
		record, _, commented := strings.Cut(line, "#")
		fields := strings.Fields(record)
		if len(fields) < 2 || net.ParseIP(fields[0]) == nil {
			out.WriteString(line)
			continue
		}
		aliases := slices.DeleteFunc(fields[1:], func(name string) bool {
			return strings.EqualFold(name, domain)
		})
		switch {
		case len(aliases) == len(fields)-1:
			out.WriteString(line)
		case len(aliases) > 0:
			out.WriteString(fields[0] + "\t" + strings.Join(aliases, " "))
			out.WriteString(line[len(strings.TrimRight(record, " \t\r\n")):])
		case commented:
			out.WriteString(line[len(record):])
		}
	}
	if out.Len() > 0 && out.Bytes()[out.Len()-1] != '\n' {
		out.WriteByte('\n')
	}
	out.WriteString(ip + "\t" + domain + "\n")
	return out.Bytes()
}

func linkHosts(source, dest string) error {
	err := os.Link(source, dest)
	if !os.IsExist(err) {
		return err
	}
	original, srcErr := os.Lstat(source)
	existing, dstErr := os.Lstat(dest)
	if srcErr == nil && dstErr == nil && os.SameFile(original, existing) {
		return nil
	}
	return err
}

func setHostsPermissions(f *os.File, original os.FileInfo) error {
	stat := original.Sys().(*syscall.Stat_t)
	if err := f.Chown(int(stat.Uid), int(stat.Gid)); err != nil {
		return err
	}
	return f.Chmod(original.Mode().Perm())
}
