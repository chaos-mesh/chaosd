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

package utils

import (
	"fmt"
	"math"
	"strconv"

	"github.com/alecthomas/units"
)

var (
	// See https://en.wikipedia.org/wiki/Binary_prefix
	shortBinaryUnitMap = units.MakeUnitMap("", "c", 1024)
	binaryUnitMap      = units.MakeUnitMap("iB", "c", 1024)
	decimalUnitMap     = units.MakeUnitMap("B", "c", 1000)
)

// ParseUnit parses a positive disk size. Bare integers are MiB.
func ParseUnit(s string) (uint64, error) {
	if _, err := strconv.Atoi(s); err == nil {
		s += "M"
	}
	for _, unitMap := range []map[string]float64{shortBinaryUnitMap, binaryUnitMap, decimalUnitMap} {
		n, err := units.ParseUnit(s, unitMap)
		if err != nil {
			continue
		}
		// ParseUnit uses float64. At 2^63 the conversion can yield
		// either MinInt64 or MaxInt64, depending on the architecture.
		if n <= 0 || n == math.MaxInt64 {
			return 0, fmt.Errorf("disk size must be positive and fit in int64")
		}
		return uint64(n), nil
	}
	return 0, fmt.Errorf("invalid disk size or unit %q", s)
}

// DdArgBlock is command arg for dd. BlockSize is bs.Count is count.
type DdArgBlock struct {
	BlockSize string
	Count     string
}

// This func split bytes in to processNum + 1 dd arg blocks.
// Every ddArgBlock can generate one dd command.
// If bytes is bigger than processNum M ,
// bytes will be split into processNum dd commands with bs = 1M ,count = bytes/ processNum M.
// If bytes is not bigger than processNum M ,
// bytes will be split into processNum dd commands with bs = bytes / uint64(processNum) ,count = 1.
// And one ddArgBlock stand by the rest bytes will also add to the end of slice,
// even if rest bytes = 0.
func SplitBytesByProcessNum(bytes uint64, processNum uint8) ([]DdArgBlock, error) {
	if bytes == 0 {
		return []DdArgBlock{{
			BlockSize: "1M",
			Count:     "0",
		}}, nil
	}
	if processNum == 0 {
		return nil, fmt.Errorf("num must not be zero")
	}
	ddArgBlocks := make([]DdArgBlock, processNum)
	if bytes > uint64(processNum)*(1<<20) {
		count := (bytes >> 20) / uint64(processNum)
		for i := range ddArgBlocks {
			ddArgBlocks[i].Count = strconv.FormatUint(count, 10)
			ddArgBlocks[i].BlockSize = "1M"
			bytes -= count << 20
		}
	} else {
		blockSize := bytes / uint64(processNum)
		for i := range ddArgBlocks {
			ddArgBlocks[i].Count = "1"
			ddArgBlocks[i].BlockSize = strconv.FormatUint(blockSize, 10) + "c"
			bytes -= blockSize
		}
	}

	if bytes == 0 {
		ddArgBlocks = append(ddArgBlocks, DdArgBlock{
			Count:     "0",
			BlockSize: "1M",
		})
	} else {
		ddArgBlocks = append(ddArgBlocks, DdArgBlock{
			Count:     "1",
			BlockSize: strconv.FormatUint(bytes, 10) + "c",
		})
	}
	return ddArgBlocks, nil
}
