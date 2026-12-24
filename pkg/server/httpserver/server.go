// Copyright 2020 Chaos Mesh Authors.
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

// Package httpserver exposes Chaosd experiments and system operations over HTTP.
package httpserver

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/joomcode/errorx"
	"github.com/pingcap/log"
	"go.uber.org/zap"
	"gorm.io/gorm"

	"github.com/chaos-mesh/chaosd/pkg/config"
	"github.com/chaos-mesh/chaosd/pkg/core"
	"github.com/chaos-mesh/chaosd/pkg/scheduler"
	"github.com/chaos-mesh/chaosd/pkg/server/chaosd"
	"github.com/chaos-mesh/chaosd/pkg/server/utils"
	"github.com/chaos-mesh/chaosd/pkg/swaggerserver"
)

//revive:disable-next-line:var-naming Preserve the public type; HTTPServer is already a protocol constant.
type HttpServer struct {
	conf  *config.Config
	chaos *chaosd.Server
	exp   core.ExperimentStore
}

func NewServer(
	conf *config.Config,
	chaos *chaosd.Server,
	exp core.ExperimentStore,
) *HttpServer {
	return &HttpServer{
		conf:  conf,
		chaos: chaos,
		exp:   exp,
	}
}

func Register(s *HttpServer, scheduler scheduler.Scheduler) {
	if s.conf.Platform != config.LocalPlatform {
		return
	}

	go func() {
		if err := s.startHTTPServer(); err != nil {
			log.Fatal("failed to start HTTP server", zap.Error(err))
		}
	}()
	go func() {
		if err := s.startHTTPSServer(); err != nil {
			log.Fatal("failed to start HTTPS server", zap.Error(err))
		}
	}()
	scheduler.Start()
}

func (s *HttpServer) startHTTPServer() error {
	httpServerAddr := s.conf.Address()
	log.Info("starting HTTP server", zap.String("address", httpServerAddr))
	e := gin.Default()
	e.Use(utils.MWHandleErrors())
	s.systemHandler(e)
	if s.serverMode() == HTTPServer {
		s.handler(e)
	}
	return e.Run(httpServerAddr)
}

func (s *HttpServer) handler(engine *gin.Engine) {
	api := engine.Group("/api")
	{
		api.GET("/swagger/*any", swaggerserver.Handler())
	}

	attack := api.Group("/attack")
	{
		attack.POST("/process", s.createProcessAttack)
		attack.POST("/stress", s.createStressAttack)
		attack.POST("/network", s.createNetworkAttack)
		attack.POST("/disk", s.createDiskAttack)
		attack.POST("/file", s.createFileAttack)
		attack.POST("/host", s.createHostAttack)
		attack.POST("/clock", s.createClockAttack)
		attack.POST("/http", s.createHTTPAttack)
		attack.POST("/jvm", s.createJVMAttack)
		attack.POST("/kafka", s.createKafkaAttack)
		attack.POST("/vm", s.createVMAttack)
		attack.POST("/redis", s.createRedisAttack)
		attack.POST("/user_defined", s.createUserDefinedAttack)

		attack.DELETE("/:uid", s.recoverAttack)
	}

	experiments := api.Group("/experiments")
	{
		experiments.GET("/", s.listExperiments)
		experiments.GET("/:uid/runs", s.listExperimentRuns)
	}
}

func (s *HttpServer) systemHandler(engine *gin.Engine) {
	api := engine.Group("/api")
	system := api.Group("/system")
	{
		system.GET("/health", s.healthcheck)
		system.GET("/version", s.version)
	}
}

// Reject unknown fields and check field presence only on creation.
// Recovery snapshots may contain fields written by older versions of chaosd.
func bindAttack(c *gin.Context, attack interface {
	GetUID() string
	AttackKind() string
	SetKind(string)
}) (func(string) bool, bool) {
	kind := attack.AttackKind()
	body, err := c.GetRawData()
	if err != nil {
		_ = c.AbortWithError(http.StatusBadRequest, utils.ErrInvalidRequest.WrapWithNoMessage(err))
		return nil, false
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		_ = c.AbortWithError(http.StatusBadRequest, utils.ErrInvalidRequest.WrapWithNoMessage(err))
		return nil, false
	}
	if fields == nil {
		handleError(c, core.ErrAttackConfigValidation.New("expected a JSON object"))
		return nil, false
	}
	if strict, ok := attack.(interface{ UnmarshalStrictJSON([]byte) error }); ok {
		err = strict.UnmarshalStrictJSON(body)
	} else {
		dec := json.NewDecoder(bytes.NewReader(body))
		dec.DisallowUnknownFields()
		err = dec.Decode(attack)
	}
	if err != nil {
		_ = c.AbortWithError(http.StatusBadRequest, utils.ErrInvalidRequest.WrapWithNoMessage(err))
		return nil, false
	}
	attack.SetKind(kind)
	// Match encoding/json's case-insensitive keys. Optional nulls use defaults.
	present := make(map[string]bool)
	for key, raw := range fields {
		name := strings.ToLower(key)
		if name == "uid" || string(raw) != "null" {
			present[name] = true
		}
	}
	supplied := func(name string) bool { return present[strings.ToLower(name)] }
	if supplied("uid") {
		if err := core.ValidateExperimentUID(attack.GetUID()); err != nil {
			handleError(c, err)
			return nil, false
		}
	}
	return supplied, true
}

// @Summary Create process attack.
// @Description Create process attack.
// @Tags attack
// @Produce json
// @Param request body core.ProcessCommand true "Request body"
// @Success 200 {object} utils.Response
// @Failure 400 {object} utils.APIError
// @Failure 500 {object} utils.APIError
// @Router /api/attack/process [post]
func (s *HttpServer) createProcessAttack(c *gin.Context) {
	attack := core.NewProcessCommand()
	if _, ok := bindAttack(c, attack); !ok {
		return
	}

	attack.CompleteDefaults()
	if err := attack.Validate(); err != nil {
		err = core.ErrAttackConfigValidation.Wrap(err, "attack config validation failed")
		handleError(c, err)
		return
	}

	uid, err := s.chaos.ExecuteAttack(chaosd.ProcessAttack, attack, core.ServerMode)
	if err != nil {
		handleError(c, err)
		return
	}

	c.JSON(http.StatusOK, utils.AttackSuccessResponse(uid))
}

// @Summary Create network attack.
// @Description For down and flood, set a positive duration such as 30s. Flood requires at least 10ms and a positive iperf rate. Immediate runs also accept seconds. Keep numbers and units together in bandwidth and flood rates, e.g. 10mbps or 10M, 1M.
// @Tags attack
// @Produce json
// @Param request body core.NetworkCommand true "Request body"
// @Success 200 {object} utils.Response
// @Failure 400 {object} utils.APIError
// @Failure 500 {object} utils.APIError
// @Router /api/attack/network [post]
func (s *HttpServer) createNetworkAttack(c *gin.Context) {
	attack := core.NewNetworkCommand()
	if _, ok := bindAttack(c, attack); !ok {
		return
	}

	attack.CompleteDefaults()
	if err := attack.Validate(); err != nil {
		err = core.ErrAttackConfigValidation.Wrap(err, "attack config validation failed")
		handleError(c, err)
		return
	}

	uid, err := s.chaos.ExecuteAttack(chaosd.NetworkAttack, attack, core.ServerMode)
	if err != nil {
		handleError(c, err)
		return
	}

	c.JSON(http.StatusOK, utils.AttackSuccessResponse(uid))
	if attack.Action == core.NetworkNICDownAction {
		// The interface may carry this response. Flush it before the
		// helper is released to bring the interface down.
		c.Writer.Flush()
		s.chaos.ReleaseNICDown(uid)
	}
}

// @Summary Create stress attack.
// @Description For CPU stress, specify load (1 to 100 percent per worker) and workers (nonzero). For memory stress, specify a fixed total size (e.g. 100MiB), optional workers (default 1) and time to reach that size (default 0s).
// @Tags attack
// @Produce json
// @Param request body core.StressCommand true "Request body"
// @Success 200 {object} utils.Response
// @Failure 400 {object} utils.APIError
// @Failure 500 {object} utils.APIError
// @Router /api/attack/stress [post]
func (s *HttpServer) createStressAttack(c *gin.Context) {
	attack := core.NewStressCommand()
	supplied, ok := bindAttack(c, attack)
	if !ok {
		return
	}
	if attack.Action == core.StressMemAction {
		if !supplied("workers") {
			attack.Workers = core.DefaultMemoryWorkers
		}
		if !supplied("time") {
			attack.Time = core.DefaultMemoryTime
		}
	}

	if err := attack.Validate(); err != nil {
		err = core.ErrAttackConfigValidation.Wrap(err, "attack config validation failed")
		handleError(c, err)
		return
	}

	uid, err := s.chaos.ExecuteAttack(chaosd.StressAttack, attack, core.ServerMode)
	if err != nil {
		handleError(c, err)
		return
	}

	c.JSON(http.StatusOK, utils.AttackSuccessResponse(uid))
}

// @Summary Create disk attack.
// @Description Create disk attack.
// @Tags attack
// @Produce json
// @Param request body core.DiskOption true "Request body"
// @Success 200 {object} utils.Response
// @Failure 400 {object} utils.APIError
// @Failure 500 {object} utils.APIError
// @Router /api/attack/disk [post]
func (s *HttpServer) createDiskAttack(c *gin.Context) {
	options := core.NewDiskOptionForServer()
	if _, ok := bindAttack(c, options); !ok {
		return
	}

	options.CompleteDefaults()
	attackConfig, err := options.PreProcess()
	if err != nil {
		err = core.ErrAttackConfigValidation.Wrap(err, "attack config validation failed")
		handleError(c, err)
		return
	}

	uid, err := s.chaos.ExecuteAttack(chaosd.DiskServerAttack, attackConfig, core.ServerMode)
	if err != nil {
		handleError(c, err)
		return
	}

	c.JSON(http.StatusOK, utils.AttackSuccessResponse(uid))
}

// @Summary Create file attack.
// @Description Create file attack.
// @Tags attack
// @Produce json
// @Param request body core.FileCommand true "Request body"
// @Success 200 {object} utils.Response
// @Failure 400 {object} utils.APIError
// @Failure 500 {object} utils.APIError
// @Router /api/attack/file [post]
func (s *HttpServer) createFileAttack(c *gin.Context) {
	attack := core.NewFileCommand()
	supplied, ok := bindAttack(c, attack)
	if !ok {
		return
	}
	if attack.Action == core.FileAppendAction && !supplied("count") {
		attack.Count = core.DefaultAppendCount
	}

	if err := attack.Validate(); err != nil {
		err = core.ErrAttackConfigValidation.Wrap(err, "attack config validation failed")
		handleError(c, err)
		return
	}

	uid, err := s.chaos.ExecuteAttack(chaosd.FileAttack, attack, core.ServerMode)
	if err != nil {
		handleError(c, err)
		return
	}

	c.JSON(http.StatusOK, utils.AttackSuccessResponse(uid))
}

// @Summary Create host attack.
// @Description Shut down or reboot the host. These actions cannot be recovered.
// @Tags attack
// @Produce json
// @Param request body core.HostCommand true "Request body"
// @Success 200 {object} utils.Response
// @Failure 400 {object} utils.APIError
// @Failure 500 {object} utils.APIError
// @Router /api/attack/host [post]
func (s *HttpServer) createHostAttack(c *gin.Context) {
	attack := core.NewHostCommand()
	if _, ok := bindAttack(c, attack); !ok {
		return
	}

	attack.CompleteDefaults()
	if err := attack.Validate(); err != nil {
		err = core.ErrAttackConfigValidation.Wrap(err, "attack config validation failed")
		handleError(c, err)
		return
	}

	uid, err := s.chaos.ExecuteAttack(chaosd.HostAttack, attack, core.ServerMode)
	if err != nil {
		handleError(c, err)
		return
	}

	c.JSON(http.StatusOK, utils.AttackSuccessResponse(uid))
}

// @Summary Create clock attack.
// @Description Create clock attack.
// @Tags attack
// @Produce json
// @Param request body core.ClockOption true "Request body"
// @Success 200 {object} utils.Response
// @Failure 400 {object} utils.APIError
// @Failure 500 {object} utils.APIError
// @Router /api/attack/clock [post]
func (s *HttpServer) createClockAttack(c *gin.Context) {
	options := core.NewClockOption()
	if _, ok := bindAttack(c, options); !ok {
		return
	}

	err := options.PreProcess()
	if err != nil {
		err = core.ErrAttackConfigValidation.Wrap(err, "attack config validation failed")
		handleError(c, err)
		return
	}
	uid, err := s.chaos.ExecuteAttack(chaosd.ClockAttack, options, core.ServerMode)
	if err != nil {
		handleError(c, err)
		return
	}

	c.JSON(http.StatusOK, utils.AttackSuccessResponse(uid))
}

// @Summary Create http attack.
// @Description The request action sends count GETs. Scheduled requests may omit duration.
// @Tags attack
// @Produce json
// @Param request body core.HTTPAttackOption true "Request body"
// @Success 200 {object} utils.Response
// @Failure 400 {object} utils.APIError
// @Failure 500 {object} utils.APIError
// @Router /api/attack/http [post]
func (s *HttpServer) createHTTPAttack(c *gin.Context) {
	attack := core.NewHTTPAttackOption()
	if _, ok := bindAttack(c, attack); !ok {
		return
	}

	attackConfig, err := attack.PreProcess()
	if err != nil {
		err = core.ErrAttackConfigValidation.Wrap(err, "attack config validation failed")
		handleError(c, err)
		return
	}

	uid, err := s.chaos.ExecuteAttack(chaosd.HTTPAttack, attackConfig, core.ServerMode)
	if err != nil {
		handleError(c, err)
		return
	}

	c.JSON(http.StatusOK, utils.AttackSuccessResponse(uid))
}

// @Summary Create JVM attack.
// @Description For latency and mysql, latency accepts integer milliseconds or a Go duration string such as "1.5s".
// @Tags attack
// @Produce json
// @Param request body core.JVMCommand true "Request body"
// @Success 200 {object} utils.Response
// @Failure 400 {object} utils.APIError
// @Failure 500 {object} utils.APIError
// @Router /api/attack/jvm [post]
func (s *HttpServer) createJVMAttack(c *gin.Context) {
	options := core.NewJVMCommand()
	if _, ok := bindAttack(c, options); !ok {
		return
	}

	if err := options.Validate(); err != nil {
		err = core.ErrAttackConfigValidation.Wrap(err, "attack config validation failed")
		handleError(c, err)
		return
	}
	options.CompleteDefaults()

	uid, err := s.chaos.ExecuteAttack(chaosd.JVMAttack, options, core.ServerMode)
	if err != nil {
		handleError(c, err)
		return
	}

	c.JSON(http.StatusOK, utils.AttackSuccessResponse(uid))
}

// @Summary Create Kafka attack.
// @Description Create Kafka attack.
// @Tags attack
// @Produce json
// @Param request body core.KafkaCommand true "Request body"
// @Success 200 {object} utils.Response
// @Failure 400 {object} utils.APIError
// @Failure 500 {object} utils.APIError
// @Router /api/attack/kafka [post]
func (s *HttpServer) createKafkaAttack(c *gin.Context) {
	options := core.NewKafkaCommand()
	if _, ok := bindAttack(c, options); !ok {
		return
	}

	options.CompleteDefaults()
	if err := options.Validate(); err != nil {
		err = core.ErrAttackConfigValidation.Wrap(err, "attack config validation failed")
		handleError(c, err)
		return
	}

	uid, err := s.chaos.ExecuteAttack(chaosd.KafkaAttack, options, core.ServerMode)
	if err != nil {
		handleError(c, err)
		return
	}

	c.JSON(http.StatusOK, utils.AttackSuccessResponse(uid))
}

// @Summary Create VM attack.
// @Description Create VM attack.
// @Tags attack
// @Produce json
// @Param request body core.VMOption true "Request body"
// @Success 200 {object} utils.Response
// @Failure 400 {object} utils.APIError
// @Failure 500 {object} utils.APIError
// @Router /api/attack/vm [post]
func (s *HttpServer) createVMAttack(c *gin.Context) {
	options := core.NewVMOption()
	if _, ok := bindAttack(c, options); !ok {
		return
	}

	options.CompleteDefaults()
	if err := options.Validate(); err != nil {
		err = core.ErrAttackConfigValidation.Wrap(err, "attack config validation failed")
		handleError(c, err)
		return
	}

	uid, err := s.chaos.ExecuteAttack(chaosd.VMAttack, options, core.ServerMode)
	if err != nil {
		handleError(c, err)
		return
	}

	c.JSON(http.StatusOK, utils.AttackSuccessResponse(uid))
}

// @Summary Create redis attack.
// @Description For cacheLimit, use cacheSize (e.g. 100mb or 0 to remove the limit) or a percentage of current maxmemory that yields at least one byte. Sentinel stop and restart default flushConfig to true.
// @Tags attack
// @Produce json
// @Param request body core.RedisCommand true "Request body"
// @Success 200 {object} utils.Response
// @Failure 400 {object} utils.APIError
// @Failure 500 {object} utils.APIError
// @Router /api/attack/redis [post]
func (s *HttpServer) createRedisAttack(c *gin.Context) {
	attack := core.NewRedisCommand()
	supplied, ok := bindAttack(c, attack)
	if !ok {
		return
	}
	if (attack.Action == core.RedisSentinelRestartAction || attack.Action == core.RedisSentinelStopAction) && !supplied("flushConfig") {
		attack.FlushConfig = true
	}

	attack.CompleteDefaults()
	if err := attack.Validate(); err != nil {
		err = core.ErrAttackConfigValidation.Wrap(err, "attack config validation failed")
		handleError(c, err)
		return
	}

	uid, err := s.chaos.ExecuteAttack(chaosd.RedisAttack, attack, core.ServerMode)
	if err != nil {
		handleError(c, err)
		return
	}

	c.JSON(http.StatusOK, utils.AttackSuccessResponse(uid))
}

// @Summary Create user defined attack.
// @Description Create user defined attack.
// @Tags attack
// @Produce json
// @Param request body core.UserDefinedOption true "Request body"
// @Success 200 {object} utils.Response
// @Failure 400 {object} utils.APIError
// @Failure 500 {object} utils.APIError
// @Router /api/attack/user_defined [post]
func (s *HttpServer) createUserDefinedAttack(c *gin.Context) {
	attack := core.NewUserDefinedOption()
	if _, ok := bindAttack(c, attack); !ok {
		return
	}

	attack.CompleteDefaults()
	if err := attack.Validate(); err != nil {
		err = core.ErrAttackConfigValidation.Wrap(err, "attack config validation failed")
		handleError(c, err)
		return
	}

	uid, err := s.chaos.ExecuteAttack(chaosd.UserDefinedAttack, attack, core.ServerMode)
	if err != nil {
		handleError(c, err)
		return
	}

	c.JSON(http.StatusOK, utils.AttackSuccessResponse(uid))
}

// @Summary Create recover attack.
// @Description Create recover attack.
// @Tags attack
// @Produce json
// @Param uid path string true "uid"
// @Success 200 {object} utils.Response
// @Failure 500 {object} utils.APIError
// @Router /api/attack/{uid} [delete]
func (s *HttpServer) recoverAttack(c *gin.Context) {
	uid := c.Param("uid")
	err := s.chaos.RecoverAttack(uid)
	if err != nil {
		handleError(c, err)
		return
	}

	c.JSON(http.StatusOK, utils.RecoverSuccessResponse(uid))
}

func handleError(c *gin.Context, err error) {
	if err == gorm.ErrRecordNotFound {
		_ = c.AbortWithError(http.StatusNotFound, utils.ErrNotFound.WrapWithNoMessage(err))
		return
	}
	if errorx.IsOfType(err, core.ErrAttackConfigValidation) {
		_ = c.AbortWithError(http.StatusBadRequest, utils.ErrInvalidRequest.WrapWithNoMessage(err))
	} else {
		_ = c.AbortWithError(http.StatusInternalServerError, utils.ErrInternalServer.WrapWithNoMessage(err))
	}
}
