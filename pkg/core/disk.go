// Copyright 2021 Chaos Mesh Authors.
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

package core

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/pingcap/errors"
	"github.com/pingcap/log"
	"go.uber.org/zap"

	"github.com/chaos-mesh/chaosd/pkg/utils"
)

const (
	DiskFillAction         = "fill"
	DiskWritePayloadAction = "write-payload"
	DiskReadPayloadAction  = "read-payload"
)

var _ AttackConfig = &DiskAttackConfig{}

type DiskAttackConfig struct {
	CommonAttackConfig
	DdOptions       *[]DdOption
	FAllocateOption *FAllocateOption
	Path            string
}

func (d *DiskAttackConfig) Validate() error {
	if d.Duration != "" {
		if d.Action == DiskReadPayloadAction || d.Action == DiskWritePayloadAction {
			return d.validatePositiveDuration()
		}
		if _, err := d.ScheduleDuration(); err != nil {
			return errors.New("provide a valid duration for the attack")
		}
	}
	return d.CommonAttackConfig.Validate()
}

func (d DiskAttackConfig) RecoverData() string {
	data, _ := json.Marshal(d)

	return string(data)
}

var DdCommand = utils.Command{Name: "dd"}

type DdOption struct {
	ReadPath  string `dd:"if"`
	WritePath string `dd:"of"`
	BlockSize string `dd:"bs"`
	Count     string `dd:"count"`
	Iflag     string `dd:"iflag"`
	Oflag     string `dd:"oflag"`
	Conv      string `dd:"conv"`
}

var FAllocateCommand = utils.Command{Name: "fallocate"}

type FAllocateOption struct {
	LengthOpt string `fallocate:"-"`
	Length    string `fallocate:"-"`
	FileName  string `fallocate:"-"`
}

type DiskOption struct {
	CommonAttackConfig

	Size              string `json:"size,omitempty"`
	Path              string `json:"path,omitempty"`
	Percent           string `json:"percent,omitempty"`
	PayloadProcessNum uint8  `json:"payload-process-num,omitempty"`

	FillByFallocate bool `json:"fallocate,omitempty"`
}

func NewDiskOption() *DiskOption {
	return &DiskOption{
		Kind:              DiskAttack,
		PayloadProcessNum: 1,
		FillByFallocate:   true,
	}
}

func NewDiskOptionForServer() *DiskOption {
	return &DiskOption{
		Kind:              DiskServerAttack,
		PayloadProcessNum: 1,
		FillByFallocate:   true,
	}
}

func (opt *DiskOption) PreProcess() (*DiskAttackConfig, error) {
	config := DiskAttackConfig{CommonAttackConfig: opt.CommonAttackConfig}
	if err := config.Validate(); err != nil {
		return nil, err
	}

	if opt.Size != "" && opt.Percent != "" {
		return nil, errors.New("only one of size and percent can be set")
	}
	if opt.PayloadProcessNum == 0 && (opt.Action != DiskFillAction || !opt.FillByFallocate) {
		return nil, errors.New("payload process count must be positive")
	}
	path, err := initPath(opt)
	if err != nil {
		return nil, err
	}

	byteSize, err := initSize(opt)
	if err != nil {
		return nil, err
	}

	if opt.Action == DiskFillAction && opt.FillByFallocate {
		return &DiskAttackConfig{
			CommonAttackConfig: opt.CommonAttackConfig,
			DdOptions:          nil,
			FAllocateOption: &FAllocateOption{
				LengthOpt: "-l",
				Length:    strconv.FormatUint(byteSize, 10),
				FileName:  path,
			},
			Path: path,
		}, nil
	}

	ddOptions, err := initDdOptions(opt, path, byteSize)
	if err != nil {
		return nil, err
	}
	return &DiskAttackConfig{
		CommonAttackConfig: opt.CommonAttackConfig,
		DdOptions:          &ddOptions,
		FAllocateOption:    nil,
		Path:               path,
	}, nil
}

func initDdOptions(opt *DiskOption, path string, byteSize uint64) ([]DdOption, error) {
	if byteSize < uint64(opt.PayloadProcessNum) {
		return nil, errors.New("disk size must provide at least one byte per process")
	}
	ddBlocks, err := utils.SplitBytesByProcessNum(byteSize, opt.PayloadProcessNum)
	if err != nil {
		log.Error("fail to split disk size", zap.Error(err))
		return nil, err
	}
	var ddOpts []DdOption
	switch opt.Action {
	case DiskFillAction:
		for _, block := range ddBlocks {
			ddOpts = append(ddOpts, DdOption{
				ReadPath:  "/dev/zero",
				WritePath: path,
				BlockSize: block.BlockSize,
				Count:     block.Count,
				Iflag:     "fullblock", // fullblock : accumulate full blocks of input.
				Oflag:     "append",
				Conv:      "notrunc", // notrunc : do not truncate the output file.
			})
		}
	case DiskWritePayloadAction:
		for _, block := range ddBlocks {
			ddOpts = append(ddOpts, DdOption{
				ReadPath:  "/dev/zero",
				WritePath: path,
				BlockSize: block.BlockSize,
				Count:     block.Count,
				Oflag:     "dsync", // dsync : use synchronized I/O for data.
			})
		}
	case DiskReadPayloadAction:
		for _, block := range ddBlocks {
			ddOpts = append(ddOpts, DdOption{
				ReadPath:  path,
				WritePath: "/dev/null",
				BlockSize: block.BlockSize,
				Count:     block.Count,
				Iflag:     "dsync,fullblock,nocache", // nocache : Request to drop cache.
			})
		}
	}
	return ddOpts, nil
}

func initPath(opt *DiskOption) (string, error) {
	switch opt.Action {
	case DiskFillAction, DiskWritePayloadAction:
		if opt.Path == "" {
			var err error
			opt.Path, err = os.Getwd()
			if err != nil {
				log.Error("unexpected err when execute os.Getwd()", zap.Error(err))
				return "", err
			}
		}

		fi, err := os.Stat(opt.Path)
		if err != nil {
			// check if Path of file is valid when Path is not empty
			if os.IsNotExist(err) {
				var b []byte
				if err := os.WriteFile(opt.Path, b, 0600); err != nil {
					return "", err
				}
				if err := os.Remove(opt.Path); err != nil {
					return "", err
				}
				return opt.Path, nil
			}
			return "", err
		}
		if fi.IsDir() {
			opt.Path, err = utils.CreateTempFile(opt.Path)
			if err != nil {
				log.Error(fmt.Sprintf("unexpected err : %v , when CreateTempFile in action %s with path %s.", err, opt.Action, opt.Path))
				return "", err
			}
			if err := os.Remove(opt.Path); err != nil {
				return "", err
			}
			return opt.Path, err
		}
		return "", fmt.Errorf("fill into an existing file")
	case DiskReadPayloadAction:
		if opt.Path == "" {
			path, err := utils.GetRootDevice()
			if err != nil {
				log.Error("err when GetRootDevice in reading payload", zap.Error(err))
				return "", err
			}
			if path == "" {
				err = fmt.Errorf("can not get root device path")
				log.Error(fmt.Sprintf("payload action: %s", opt.Action), zap.Error(err))
				return "", err
			}
			return path, nil
		}
		var fi os.FileInfo
		var err error
		if fi, err = os.Stat(opt.Path); err != nil {
			return "", err
		}
		if fi.IsDir() {
			return "", fmt.Errorf("path is a dictory, path : %s", opt.Path)
		}
		f, err := os.Open(opt.Path)
		if err != nil {
			return "", err
		}
		err = f.Close()
		if err != nil {
			return "", nil
		}
		return opt.Path, nil
	default:
		return "", fmt.Errorf("unsupported action %s", opt.Action)
	}
}

func initSize(opt *DiskOption) (uint64, error) {
	if opt.Size != "" {
		return utils.ParseUnit(opt.Size)
	}
	if opt.Percent == "" {
		return 0, errors.New("disk size or percentage is required")
	}
	// Disk percentages historically accept both "50" and "50%".
	value := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(opt.Percent), "%"))
	percent, err := strconv.ParseUint(value, 10, 8)
	if err != nil || percent == 0 || percent > 100 {
		return 0, errors.New("disk percentage must be an integer between 1 and 100")
	}
	totalSize, err := utils.GetDiskTotalSize(filepath.Dir(opt.Path))
	if err != nil {
		return 0, err
	}
	// Divide first to avoid overflowing the intermediate product.
	size := totalSize/100*percent + totalSize%100*percent/100
	if size == 0 || size > math.MaxInt64 {
		return 0, errors.New("disk size must be positive and fit in int64")
	}
	return size, nil
}
