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
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/dustin/go-humanize"
	"github.com/magiconair/properties"
	"github.com/pingcap/errors"
	"github.com/pingcap/log"
	perr "github.com/pkg/errors"
	client "github.com/segmentio/kafka-go"
	"github.com/segmentio/kafka-go/sasl/plain"
	"github.com/segmentio/kafka-go/sasl/scram"
	"go.uber.org/zap"

	"github.com/chaos-mesh/chaosd/pkg/core"
)

type kafkaAttack struct{}

var KafkaAttack AttackType = kafkaAttack{}

func (j kafkaAttack) Attack(options core.AttackConfig, _ Environment) (err error) {
	attack := options.(*core.KafkaCommand)
	switch attack.Action {
	case core.KafkaFillAction:
		return attackKafkaFill(context.TODO(), attack)
	case core.KafkaFloodAction:
		return attackKafkaFlood(context.TODO(), attack)
	case core.KafkaIOAction:
		return attackKafkaIO(attack)
	default:
		return errors.Errorf("invalid action: %s", attack.Action)
	}
}

func (j kafkaAttack) Recover(exp core.Experiment, env Environment) error {
	attack := new(core.KafkaCommand)
	if err := json.Unmarshal([]byte(exp.RecoverCommand), attack); err != nil {
		return perr.Wrap(err, "unmarshal kafka command")
	}
	switch attack.Action {
	case core.KafkaFillAction:
		return recoverKafkaFill(attack)
	case core.KafkaIOAction:
		return recoverKafkaIO(attack, env)
	default:
		return nil
	}
}

func newDialer(attack *core.KafkaCommand) (dialer *client.Dialer, err error) {
	dialer = &client.Dialer{
		Timeout:   10 * time.Second,
		DualStack: true,
	}
	if attack.Username != "" {
		switch core.KafkaAuthMechanism(attack.AuthMechanism) {
		case core.SaslPlain:
			dialer.SASLMechanism = plain.Mechanism{
				Username: attack.Username,
				Password: attack.Password,
			}
		case core.SaslScream256:
			dialer.SASLMechanism, err = scram.Mechanism(scram.SHA256, attack.Username, attack.Password)
		case core.SaslScram512:
			dialer.SASLMechanism, err = scram.Mechanism(scram.SHA512, attack.Username, attack.Password)
		default:
			return nil, errors.Errorf("invalid auth mechanism: %s", attack.AuthMechanism)
		}
		if err != nil {
			return nil, perr.Wrap(err, "create scram mechanism")
		}
	}
	return dialer, nil
}

func dial(attack *core.KafkaCommand) (conn *client.Conn, err error) {
	endpoint := fmt.Sprintf("%s:%d", attack.Host, attack.Port)
	dialer, err := newDialer(attack)
	if err != nil {
		return nil, perr.Wrap(err, "new dialer")
	}
	conn, err = dialer.Dial("tcp", endpoint)
	if err != nil {
		return nil, perr.Wrapf(err, "dial endpoint: %s", endpoint)
	}
	return conn, nil
}

func dialPartition(ctx context.Context, attack *core.KafkaCommand, partition int) (conn *client.Conn, err error) {
	endpoint := fmt.Sprintf("%s:%d", attack.Host, attack.Port)
	dialer, err := newDialer(attack)
	if err != nil {
		return nil, perr.Wrap(err, "new dialer")
	}
	conn, err = dialer.DialLeader(ctx, "tcp", endpoint, attack.Topic, partition)
	if err != nil {
		return nil, perr.Wrapf(err, "dial endpoint: %s", endpoint)
	}
	return conn, nil
}

func getPartitions(attack *core.KafkaCommand) (partitions []int, err error) {
	dialer, err := newDialer(attack)
	if err != nil {
		return nil, err
	}

	endpoint := fmt.Sprintf("%s:%d", attack.Host, attack.Port)
	conn, err := dialer.Dial("tcp", endpoint)
	if err != nil {
		return nil, errors.Wrapf(err, "dial endpoint: %s", endpoint)
	}

	if attack.Topic == "" {
		return nil, errors.New("topic is required")
	}
	pars, err := conn.ReadPartitions(attack.Topic)
	if err != nil {
		return nil, errors.Wrapf(err, "read partitions of topic %s", attack.Topic)
	}
	for _, par := range pars {
		if par.Error != nil {
			return nil, errors.Wrap(err, "read partition")
		}
		partitions = append(partitions, par.ID)
	}
	return partitions, nil
}

func prepareKafkaFillConfig(attack *core.KafkaCommand) error {
	// Directory write access alone does not grant permission to preserve
	// a different file owner or group. Check before producing messages.
	target, err := resolveKafkaConfig(attack.ConfigFile)
	if err != nil {
		return err
	}
	if p := target.permissions; int(p.UID) != os.Geteuid() || int(p.GID) != os.Getegid() {
		probe, err := target.stage(nil)
		if err != nil {
			return perr.Wrap(err, "cannot preserve Kafka config permissions")
		}
		if err := os.Remove(probe); err != nil {
			return err
		}
	}
	// Use the checked path even if the supplied symlink moves during the fill.
	attack.ConfigFile = target.name
	return nil
}

func attackKafkaFill(ctx context.Context, attack *core.KafkaCommand) (err error) {
	// A scheduled run can start long after its configuration was validated.
	if attack.Cron() != "" {
		if err := attack.Validate(); err != nil {
			return err
		}
	}
	if err := prepareKafkaFillConfig(attack); err != nil {
		return err
	}
	// TODO: make it configurable
	const messagePerRequest = 128
	msg := make([]byte, attack.MessageSize)
	msgList := make([]client.Message, 0, messagePerRequest)
	for range messagePerRequest {
		msgList = append(msgList, client.Message{Topic: attack.Topic, Value: msg})
	}

	partitions, err := getPartitions(attack)
	if err != nil {
		return err
	}

	writeChan := make(chan uint64)
	errChan := make(chan error)
	c, cancel := context.WithCancel(ctx)
	defer cancel()

	for _, partition := range partitions {
		p := partition
		go func() {
			conn, err := dialPartition(c, attack, p)
			if err != nil {
				errChan <- err
				return
			}

			for c.Err() == nil {
				n, err := conn.WriteMessages(msgList...)
				if err != nil {
					errChan <- perr.Wrap(err, "write messages")
					return
				}
				writeChan <- uint64(n)
			}
		}()
	}

	start := time.Now()
	written := "0 B"
	bytes := uint64(0)

	err = func() error {
		for {
			select {
			case <-ctx.Done():
				return nil
			case err := <-errChan:
				return err
			case n := <-writeChan:
				bytes += uint64(n)
				newWritten := humanize.Bytes(bytes)
				if newWritten != written {
					written = newWritten
					log.Info(fmt.Sprintf("write %s in %s", written, time.Since(start)))
				}
				if bytes >= attack.MaxBytes {
					return nil
				}
			}
		}
	}()

	if err != nil {
		return err
	}

	return setRetentionBytes(attack)
}

func recoverKafkaFill(attack *core.KafkaCommand) error {
	if err := restoreKafkaConfig(attack); err != nil {
		return perr.Wrap(err, "restore Kafka config")
	}
	return reloadKafka(attack.ReloadCommand)
}

func restoreKafkaConfig(attack *core.KafkaCommand) error {
	// Fill saves the resolved absolute path. Check the parent separately so
	// a redirected directory is also rejected when the file is missing.
	if attack.OriginConfigPermissions != nil {
		dir := filepath.Dir(attack.ConfigFile)
		resolved, err := filepath.EvalSymlinks(dir)
		if err != nil {
			return err
		}
		if resolved != dir {
			return fmt.Errorf("saved Kafka config directory %q now points to %q", dir, resolved)
		}
	}

	target, err := kafkaConfigAt(attack.ConfigFile)
	if err != nil {
		if !os.IsNotExist(err) {
			return err
		}
		target.name = attack.ConfigFile
	}
	// Legacy records retain the current permissions or, if deleted, CreateTemp's private mode.
	if attack.OriginConfigPermissions != nil {
		target.permissions = attack.OriginConfigPermissions
	}
	return target.replace([]byte(attack.OriginConfig))
}

func setRetentionBytes(attack *core.KafkaCommand) error {
	target, err := resolveKafkaConfig(attack.ConfigFile)
	if err != nil {
		return err
	}
	if target.name != attack.ConfigFile {
		return fmt.Errorf("checked Kafka config %q now points to %q", attack.ConfigFile, target.name)
	}
	config, err := os.ReadFile(target.name)
	if err != nil {
		return perr.Wrap(err, "read config")
	}
	p, err := properties.Load(config, properties.UTF8)
	if err != nil {
		return perr.Wrapf(err, "load config file %s", target.name)
	}
	p.Set("log.retention.bytes", fmt.Sprintf("%d", attack.MaxBytes))
	if err := target.replace([]byte(p.String())); err != nil {
		return perr.Wrap(err, "write Kafka config")
	}

	attack.OriginConfig = string(config)
	attack.OriginConfigPermissions = target.permissions
	if err := reloadKafka(attack.ReloadCommand); err != nil {
		// Failed experiments cannot be recovered through RecoverAttack.
		if restoreErr := restoreKafkaConfig(attack); restoreErr != nil {
			return fmt.Errorf("%w, restoring the Kafka config also failed: %w", err, restoreErr)
		}
		return err
	}
	return nil
}

func reloadKafka(command string) error {
	return perr.Wrap(exec.Command("bash", "-c", command).Run(), "reload Kafka")
}

type kafkaConfigFile struct {
	name        string
	permissions *core.KafkaConfigPermissions
}

func resolveKafkaConfig(name string) (kafkaConfigFile, error) {
	if !filepath.IsAbs(name) {
		wd, err := os.Getwd()
		if err != nil {
			return kafkaConfigFile{}, err
		}
		// Resolve links before cleaning any ".." components, including links in PWD.
		name = wd + string(os.PathSeparator) + name
	}
	target, err := filepath.EvalSymlinks(name)
	if err != nil {
		return kafkaConfigFile{}, err
	}
	return kafkaConfigAt(target)
}

func kafkaConfigAt(target string) (kafkaConfigFile, error) {
	info, err := os.Lstat(target)
	if err != nil {
		return kafkaConfigFile{}, err
	}
	if !info.Mode().IsRegular() {
		return kafkaConfigFile{}, fmt.Errorf("expected a regular file for Kafka config %q", target)
	}
	stat := info.Sys().(*syscall.Stat_t)
	return kafkaConfigFile{name: target, permissions: &core.KafkaConfigPermissions{
		Mode: info.Mode().Perm(), UID: stat.Uid, GID: stat.Gid,
	}}, nil
}

func (target kafkaConfigFile) replace(data []byte) error {
	tmp, err := target.stage(data)
	if err != nil {
		return err
	}
	if err = os.Rename(tmp, target.name); err != nil {
		_ = os.Remove(tmp)
	}
	return err
}

func (target kafkaConfigFile) stage(data []byte) (string, error) {
	f, err := os.CreateTemp(filepath.Dir(target.name), ".chaosd-kafka-*")
	if err != nil {
		return "", err
	}
	_, err = f.Write(data)
	if p := target.permissions; err == nil && p != nil {
		if err = f.Chown(int(p.UID), int(p.GID)); err == nil {
			err = f.Chmod(p.Mode.Perm())
		}
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

func attackKafkaFlood(ctx context.Context, attack *core.KafkaCommand) (err error) {
	msg := make([]byte, attack.MessageSize)
	wg := new(sync.WaitGroup)
	for i := 0; i < int(attack.Threads); i++ {
		logger := log.L().With(zap.String("thread", fmt.Sprintf("thread-%d", i)))
		wg.Go(func() {
			conn, err := dialPartition(ctx, attack, 0)
			if err != nil {
				logger.Error(perr.Wrapf(err, "dial kafka broker: %s", fmt.Sprintf("%s:%d", attack.Host, attack.Port)).Error())
				return
			}
			defer conn.Close()
			for {
				select {
				case <-ctx.Done():
					return
				default:
					start := time.Now()
					succeeded := 0
					failed := 0
					for time.Since(start) < time.Second {
						_, err = conn.WriteMessages(client.Message{Value: msg})
						if err != nil {
							failed++
							logger.Debug("write message", zap.Error(err))
							continue
						}
						succeeded++
					}
					logger.Info(fmt.Sprintf("succeeded: %d, failed: %d", succeeded, failed))
				}
			}

		})
	}
	wg.Wait()
	return nil
}

func attackIOPath(
	attack *core.KafkaCommand,
	path string,
	stat func(string) (fs.FileInfo, error),
	chmod func(string, os.FileMode) error,
) error {
	meta, err := stat(path)
	if err != nil {
		return perr.Wrapf(err, "stat %s", path)
	}
	mode := meta.Mode()
	attack.OriginModeOfFiles[path] = uint32(meta.Mode())
	if attack.NonReadable {
		mode &= ^os.FileMode(0444)
	}
	if attack.NonWritable {
		mode &= ^os.FileMode(0222)
	}
	log.Debug(fmt.Sprintf("change permission of %s to %s", path, mode))
	err = chmod(path, mode)
	if err != nil {
		return perr.Wrapf(err, "change permission of %s", path)
	}
	return nil
}

func recoverIOPath(
	path string,
	originMode uint32,
	chmod func(string, os.FileMode) error,
) error {
	err := chmod(path, os.FileMode(originMode))
	if err != nil {
		return perr.Wrapf(err, "change permission of %s", path)
	}
	return nil
}

func attackKafkaIO(attack *core.KafkaCommand) error {
	p, err := properties.LoadFile(attack.ConfigFile, properties.UTF8)
	if err != nil {
		return perr.Wrapf(err, "load config file %s", attack.ConfigFile)
	}
	partitionDirs, err := findPartitionDirs(attack, strings.Split(p.GetString("log.dirs", "/var/lib/kafka"), ","))
	if err != nil {
		return err
	}

	for _, dirPath := range partitionDirs {
		err = attackIOPath(attack, dirPath, os.Stat, os.Chmod)
		if err != nil {
			return err
		}
		files, err := os.ReadDir(dirPath)
		if err != nil {
			return perr.Wrapf(err, "read partition dir %s", dirPath)
		}
		for _, file := range files {
			if !strings.HasSuffix(file.Name(), ".log") {
				continue
			}
			filePath := path.Join(dirPath, file.Name())
			err = attackIOPath(attack, filePath, os.Stat, os.Chmod)
			if err != nil {
				return err
			}
		}
	}

	return nil
}

func recoverKafkaIO(attack *core.KafkaCommand, _ Environment) error {
	for path, originMode := range attack.OriginModeOfFiles {
		err := recoverIOPath(path, originMode, os.Chmod)
		if err != nil {
			return err
		}
	}
	return nil
}

func findPartitionDirs(attack *core.KafkaCommand, logDirs []string) ([]string, error) {
	partitions, err := getPartitions(attack)
	if err != nil {
		return nil, err
	}
	dirs := make([]string, 0, len(partitions))

	for _, partition := range partitions {
		dirName := fmt.Sprintf("%s-%d", attack.Topic, partition)
		for _, dir := range logDirs {
			entries, err := os.ReadDir(strings.TrimSpace(dir))
			if err != nil {
				return nil, perr.Wrapf(err, "read dir: %s", dir)
			}
			for _, entry := range entries {
				if entry.IsDir() && entry.Name() == dirName {
					dirs = append(dirs, path.Join(strings.TrimSpace(dir), entry.Name()))
				}
			}

		}
	}
	return dirs, nil
}
