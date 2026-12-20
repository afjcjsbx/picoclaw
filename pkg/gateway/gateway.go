package gateway

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/agent"
	"github.com/afjcjsbx/picoclaw/pkg/audio/asr"
	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/channels"
	_ "github.com/afjcjsbx/picoclaw/pkg/channels/builtin"
	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/cron"
	"github.com/afjcjsbx/picoclaw/pkg/devices"
	runtimeevents "github.com/afjcjsbx/picoclaw/pkg/events"
	"github.com/afjcjsbx/picoclaw/pkg/fork"
	"github.com/afjcjsbx/picoclaw/pkg/gatewayipc"
	"github.com/afjcjsbx/picoclaw/pkg/health"
	"github.com/afjcjsbx/picoclaw/pkg/heartbeat"
	"github.com/afjcjsbx/picoclaw/pkg/logger"
	"github.com/afjcjsbx/picoclaw/pkg/media"
	"github.com/afjcjsbx/picoclaw/pkg/netbind"
	"github.com/afjcjsbx/picoclaw/pkg/pid"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
	"github.com/afjcjsbx/picoclaw/pkg/state"
	"github.com/afjcjsbx/picoclaw/pkg/tools"
	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

const (
	serviceShutdownTimeout  = 30 * time.Second
	providerReloadTimeout   = 30 * time.Second
	gracefulShutdownTimeout = 15 * time.Second

	// configWatcherPollInterval is deliberately coarse: hot reload is opt-in
	// and a one-minute check keeps an idle low-power gateway from waking every
	// two seconds just to stat the config file.
	configWatcherPollInterval = time.Minute

	logPath   = "logs"
	panicFile = "gateway_panic.log"
	logFile   = "gateway.log"
)

type services struct {
	cronMu           sync.RWMutex
	cronService      *cron.CronService
	HeartbeatService *heartbeat.HeartbeatService
	MediaStore       media.MediaStore
	ChannelManager   *channels.Manager
	DeviceService    *devices.Service
	HealthServer     *health.Server
	VoiceAgentCancel context.CancelFunc
	manualReloadChan chan struct{}
	reloading        atomic.Bool
	authToken        string
	ipc              bool
}

// setCronService swaps the running cron service. The health HTTP server keeps
// serving while a config reload replaces the scheduler, so readers must go
// through getCronService instead of capturing the pointer once.
func (s *services) setCronService(cs *cron.CronService) {
	s.cronMu.Lock()
	s.cronService = cs
	s.cronMu.Unlock()
}

func (s *services) getCronService() *cron.CronService {
	s.cronMu.RLock()
	defer s.cronMu.RUnlock()
	return s.cronService
}

type startupBlockedProvider struct {
	reason string
}

func (p *startupBlockedProvider) Chat(
	_ context.Context,
	_ []providers.Message,
	_ []providers.ToolDefinition,
	_ string,
	_ map[string]any,
) (*providers.LLMResponse, error) {
	return nil, fmt.Errorf("%s", p.reason)
}

func (p *startupBlockedProvider) GetDefaultModel() string {
	return ""
}

// gatewayReloadJob tracks a configuration reload running in the background.
// The signal path cancels it and waits for it to unwind before shutting down,
// so shutdown never races with a reload mutating the same services.
type gatewayReloadJob struct {
	cancel context.CancelFunc
	done   chan struct{}
}

func (j *gatewayReloadJob) cancelAndWait() {
	if j == nil {
		return
	}
	if j.cancel != nil {
		j.cancel()
	}
	<-j.done
}

// gatewayReloadLoop owns the main select loop. A reload runs in a goroutine so
// Shutdown is processed immediately: the job is canceled and the loop
// returns only once the reload has unwound.
type gatewayReloadLoop struct {
	configChanges <-chan *config.Config
	manualReloads <-chan struct{}
	reloading     *atomic.Bool
	// reload runs one reload. A nil cfg means "manual reload": the callback
	// loads and validates the file itself.
	reload func(context.Context, *config.Config) error
}

func (l *gatewayReloadLoop) run(ctx context.Context) {
	var current *gatewayReloadJob
	for {
		select {
		case <-ctx.Done():
			current.cancelAndWait()
			return
		case newCfg := <-l.configChanges:
			if !l.reloading.CompareAndSwap(false, true) {
				logger.Warn("Config reload skipped: another reload is in progress")
				continue
			}
			current = l.start(ctx, newCfg)
		case <-l.manualReloads:
			// reloadTrigger already set the reloading flag for manual reloads.
			current = l.start(ctx, nil)
		}
	}
}

func (l *gatewayReloadLoop) start(ctx context.Context, cfg *config.Config) *gatewayReloadJob {
	reloadCtx, cancel := context.WithCancel(ctx)
	job := &gatewayReloadJob{cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(job.done)
		defer l.reloading.Store(false)
		if err := l.reload(reloadCtx, cfg); err != nil {
			logger.Errorf("Config reload failed: %v", err)
		}
	}()
	return job
}

// RunOptions selects the listener for one gateway process.
type RunOptions struct {
	IPC bool
	// ForkChild, when set, runs an A2A-only child gateway launched by the fork
	// tool. It uses the same config file but overrides the listener ports, A2A
	// channel, and background services so it can run beside its parent.
	ForkChild *fork.ChildOptions
}

// Run starts the gateway runtime with its default TCP listener.
func Run(debug bool, homePath, configPath string, allowEmptyStartup bool) error {
	return RunWithOptions(context.Background(), debug, homePath, configPath, allowEmptyStartup, RunOptions{})
}

// RunWithOptions starts the gateway until its context or a shutdown signal is canceled.
func RunWithOptions(
	ctx context.Context,
	debug bool,
	homePath, configPath string,
	allowEmptyStartup bool,
	opts RunOptions,
) error {
	ctx, cancel := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer cancel()
	return run(ctx, debug, homePath, configPath, allowEmptyStartup, opts)
}

func run(
	ctx context.Context,
	debug bool,
	homePath, configPath string,
	allowEmptyStartup bool,
	opts RunOptions,
) (runErr error) {
	if opts.ForkChild != nil {
		if opts.IPC {
			return fmt.Errorf("fork child mode cannot use --ipc")
		}
		if opts.ForkChild.ParentPID > 0 {
			var cancel context.CancelFunc
			ctx, cancel = context.WithCancel(ctx)
			defer cancel()
			go watchParentProcess(ctx, opts.ForkChild.ParentPID, cancel)
		}
	}
	startedAt := time.Now()
	logSizeMB, logBackups := config.ResolveGatewayLogRotation(configPath)
	if err := logger.SetFileRotation(int64(logSizeMB)<<20, logBackups); err != nil {
		return fmt.Errorf("invalid log rotation settings: %w", err)
	}
	panicPath := filepath.Join(homePath, logPath, panicFile)
	logFilePath := filepath.Join(homePath, logPath, logFile)
	if opts.ForkChild != nil {
		runtimeDir := fork.RuntimeDir(homePath, opts.ForkChild.ID)
		panicPath = filepath.Join(runtimeDir, "panic.log")
		logFilePath = filepath.Join(runtimeDir, "gateway.log")
	}
	panicFunc, err := logger.InitPanic(panicPath)
	if err != nil {
		return fmt.Errorf("error initializing panic log: %w", err)
	}
	defer panicFunc()

	if err = logger.EnableFileLogging(logFilePath); err != nil {
		return fmt.Errorf("error enabling file logging: %w", err)
	}
	defer logger.DisableFileLogging()

	if debug {
		logger.SetLevel(logger.DEBUG)
	} else {
		logger.SetLevelFromString(config.ResolveGatewayLogLevel(configPath))
	}
	defer func() {
		if runErr != nil {
			logger.ErrorCF("gateway", "Gateway startup failed", map[string]any{
				"config_path": configPath,
				"error":       runErr.Error(),
				"home_path":   homePath,
				"allow_empty": allowEmptyStartup,
				"debug":       debug,
			})
		}
	}()

	cfg, err := config.LoadConfig(configPath)
	if err != nil {
		return fmt.Errorf("error loading config: %w", err)
	}
	if opts.ForkChild != nil {
		if err = applyForkChildConfig(cfg, opts.ForkChild); err != nil {
			return err
		}
	}

	if !opts.IPC {
		if err = preCheckConfig(cfg); err != nil {
			return fmt.Errorf("config pre-check failed: %w", err)
		}
	}

	// Debug mode permanently overrides the config log level to DEBUG.
	if debug {
		fmt.Println("🔍 Debug mode enabled")
	} else {
		effectiveLogLevel := config.EffectiveGatewayLogLevel(cfg)
		logger.SetLevelFromString(effectiveLogLevel)
		logger.Infof("Log level set to %q", effectiveLogLevel)
	}

	var listenResult netbind.OpenResult
	var pidData *pid.PidFileData
	if opts.IPC {
		listener, listenErr := gatewayipc.Listen(homePath)
		if listenErr != nil {
			return fmt.Errorf("error opening gateway IPC listener: %w", listenErr)
		}
		listenResult.Listeners = []net.Listener{listener}
	} else {
		_, result, listenErr := openGatewayListeners(cfg.Gateway.Host, cfg.Gateway.Port)
		if listenErr != nil {
			return fmt.Errorf("error opening gateway listeners: %w", listenErr)
		}
		listenResult = result
		for _, degraded := range listenResult.Degraded {
			logger.Warnf(
				"Gateway is listening on fewer interfaces than requested; some clients may be unable to connect: %s",
				degraded,
			)
		}
	}
	closeListeners := true
	defer func() {
		if !closeListeners {
			return
		}
		for _, ln := range listenResult.Listeners {
			_ = ln.Close()
		}
	}()

	if opts.ForkChild != nil {
		// A forked child shares the parent's home directory but must not touch
		// the parent's singleton PID file.
		pidData = &pid.PidFileData{PID: os.Getpid(), Token: pid.NewToken()}
	} else if opts.IPC {
		pidData, err = pid.WriteIPCPidFile(homePath)
	} else {
		pidData, err = pid.WritePidFile(homePath, listenResult.ProbeHost, cfg.Gateway.Port)
	}
	if err != nil {
		return fmt.Errorf("singleton check failed: %w", err)
	}
	if opts.ForkChild == nil {
		defer pid.RemovePidFileIfMatch(homePath, pidData.PID, pidData.Token)
	}

	execSessionHome := homePath
	if opts.ForkChild != nil {
		execSessionHome = fork.RuntimeDir(homePath, opts.ForkChild.ID)
	}
	if storeErr := tools.ConfigureExecSessionStore(tools.ExecSessionStorePath(execSessionHome)); storeErr != nil {
		logger.WarnCF("tools", "Exec session persistence is disabled", map[string]any{
			"error": storeErr.Error(),
			"store": tools.ExecSessionStorePath(execSessionHome),
		})
	}
	provider, modelID, err := createStartupProvider(cfg, allowEmptyStartup)
	if err != nil {
		return fmt.Errorf("error creating provider: %w", err)
	}

	cfg.Agents.Defaults.ModelName = providers.DefaultModelRef(cfg, modelID)

	msgBus := bus.NewMessageBus()
	agentLoop := agent.NewAgentLoop(cfg, msgBus, provider)
	msgBus.SetEventPublisher(agentLoop.RuntimeEventBus())
	publishGatewayEvent(agentLoop, runtimeevents.KindGatewayStart, startedAt, nil)

	fmt.Println("\n📦 Agent Status:")
	startupStatus := collectGatewayStartupStatus(agentLoop.GetStartupInfo())
	fmt.Printf("  • Tools: %d loaded\n", startupStatus.toolsCount)
	fmt.Printf("  • Skills: %d/%d available\n", startupStatus.skillsAvailable, startupStatus.skillsTotal)

	logger.InfoCF("agent", "Agent initialized", startupStatus.logFields)

	runningServices, err := setupAndStartServices(
		ctx, cfg, agentLoop, msgBus, pidData.Token, listenResult, opts.IPC, opts.ForkChild != nil,
	)
	if err != nil {
		shutdownGateway(&services{}, agentLoop, provider, msgBus, true)
		return err
	}
	// All services (channels + shared HTTP server) are up; mark the health
	// server ready so GET /ready reports "ready". The health endpoints are
	// mounted on the shared gateway mux, so Health.Server.Start() (which would
	// otherwise set this) is never called — we flip the flag explicitly here.
	closeListeners = false

	// Setup manual reload channel for /reload endpoint
	manualReloadChan := make(chan struct{}, 1)
	runningServices.manualReloadChan = manualReloadChan
	reloadTrigger := func() error {
		if !runningServices.reloading.CompareAndSwap(false, true) {
			return fmt.Errorf("reload already in progress")
		}
		select {
		case manualReloadChan <- struct{}{}:
			return nil
		default:
			// Should not happen, but reset flag if channel is full
			runningServices.reloading.Store(false)
			return fmt.Errorf("reload already queued")
		}
	}
	runningServices.HealthServer.SetReloadFunc(reloadTrigger)
	agentLoop.SetReloadFunc(reloadTrigger)
	runningServices.HealthServer.SetReady(true)
	publishGatewayEvent(agentLoop, runtimeevents.KindGatewayReady, startedAt, nil)

	if opts.IPC {
		fmt.Println("✓ Gateway started on local IPC")
	} else {
		for _, bindHost := range listenResult.BindHosts {
			fmt.Printf("✓ Gateway started on %s\n", net.JoinHostPort(bindHost, strconv.Itoa(cfg.Gateway.Port)))
		}
	}
	fmt.Println("Press Ctrl+C to stop")

	go agentLoop.Run(ctx)

	var configReloadChan <-chan *config.Config
	stopWatch := func() {}
	if cfg.Gateway.HotReload {
		configReloadChan, stopWatch = setupConfigWatcherPolling(
			configPath, debug, cfg.Power.ScalePollInterval(configWatcherPollInterval),
		)
		logger.Info("Config hot reload enabled")
	}
	defer stopWatch()

	reload := func(reloadCtx context.Context, newCfg *config.Config) error {
		if opts.ForkChild != nil {
			return fmt.Errorf("config reload is disabled for forked child instances")
		}
		manual := newCfg == nil
		if manual {
			logger.Info("Manual reload triggered via /reload endpoint")
		}

		err := executeReload(
			reloadCtx,
			agentLoop,
			newCfg,
			configPath,
			&provider,
			runningServices,
			msgBus,
			allowEmptyStartup,
			debug,
		)
		if err == nil && manual {
			logger.Info("Manual reload completed successfully")
		}
		return err
	}

	loop := &gatewayReloadLoop{
		configChanges: configReloadChan,
		manualReloads: manualReloadChan,
		reloading:     &runningServices.reloading,
		reload:        reload,
	}
	loop.run(ctx)

	logger.Info("Shutting down...")
	shutdownGateway(runningServices, agentLoop, provider, msgBus, true)
	return nil
}

func preCheckConfig(cfg *config.Config) error {
	if cfg.Gateway.Port <= 0 || cfg.Gateway.Port > 65535 {
		return fmt.Errorf("invalid gateway port: %d, port must be between 1 and 65535", cfg.Gateway.Port)
	}
	return nil
}

type gatewayStartupStatus struct {
	toolsCount      int
	skillsAvailable int
	skillsTotal     int
	logFields       map[string]any
}

func collectGatewayStartupStatus(startupInfo map[string]any) gatewayStartupStatus {
	status := gatewayStartupStatus{logFields: map[string]any{}}

	if toolsInfo, ok := startupInfo["tools"].(map[string]any); ok {
		if count, ok := startupInfoInt(toolsInfo["count"]); ok {
			status.toolsCount = count
			status.logFields["tools_count"] = count
		}
	}

	if skillsInfo, ok := startupInfo["skills"].(map[string]any); ok {
		if total, ok := startupInfoInt(skillsInfo["total"]); ok {
			status.skillsTotal = total
			status.logFields["skills_total"] = total
		}
		if available, ok := startupInfoInt(skillsInfo["available"]); ok {
			status.skillsAvailable = available
			status.logFields["skills_available"] = available
		}
	}

	return status
}

func startupInfoInt(value any) (int, bool) {
	switch v := value.(type) {
	case int:
		return v, true
	case int32:
		return int(v), true
	case int64:
		return int(v), true
	case float32:
		return int(v), true
	case float64:
		return int(v), true
	default:
		return 0, false
	}
}

func executeReload(
	ctx context.Context,
	agentLoop *agent.AgentLoop,
	newCfg *config.Config,
	configPath string,
	provider *providers.LLMProvider,
	runningServices *services,
	msgBus *bus.MessageBus,
	allowEmptyStartup bool,
	debug bool,
) (err error) {
	startedAt := time.Now()
	publishGatewayEvent(agentLoop, runtimeevents.KindGatewayReloadStarted, startedAt, nil)
	var reloadGeneration uint64
	if runningServices.HealthServer != nil {
		reloadGeneration = runningServices.HealthServer.BeginReload()
	}
	defer runningServices.reloading.Store(false)
	defer func() {
		if runningServices.HealthServer != nil {
			runningServices.HealthServer.FinishReload(reloadGeneration, err)
		}
		if err != nil {
			publishGatewayEvent(agentLoop, runtimeevents.KindGatewayReloadFailed, startedAt, err)
			return
		}
		publishGatewayEvent(agentLoop, runtimeevents.KindGatewayReloadCompleted, startedAt, nil)
	}()

	if newCfg == nil {
		newCfg, err = config.LoadConfig(configPath)
		if err != nil {
			return fmt.Errorf("error loading config for manual reload: %w", err)
		}
		if err = newCfg.ValidateModelList(); err != nil {
			return fmt.Errorf("config validation failed: %w", err)
		}
	}

	// Apply the same sanity checks as startup so a reload cannot install a
	// config that startup would have rejected.
	if !runningServices.ipc {
		if err = preCheckConfig(newCfg); err != nil {
			return fmt.Errorf("config pre-check failed: %w", err)
		}
	}

	err = handleConfigReload(ctx, agentLoop, newCfg, provider, runningServices, msgBus, allowEmptyStartup, debug)
	return err
}

func createStartupProvider(
	cfg *config.Config,
	allowEmptyStartup bool,
) (providers.LLMProvider, string, error) {
	modelName := cfg.Agents.Defaults.GetModelName()
	if modelName == "" && allowEmptyStartup {
		reason := "no default model configured; gateway started in limited mode"
		fmt.Printf("⚠ Warning: %s\n", reason)
		logger.WarnCF("gateway", "Gateway started without default model", map[string]any{
			"limited_mode": true,
		})
		return &startupBlockedProvider{reason: reason}, "", nil
	}

	provider, modelID, err := providers.CreateProvider(cfg)
	if err != nil {
		return nil, "", err
	}
	return provider, modelID, nil
}

func setupAndStartServices(
	ctx context.Context,
	cfg *config.Config,
	agentLoop *agent.AgentLoop,
	msgBus *bus.MessageBus,
	authToken string,
	listenResult netbind.OpenResult,
	ipc bool,
	forkChild bool,
) (_ *services, startErr error) {
	runningServices := &services{ipc: ipc}
	defer func() {
		if startErr != nil {
			stopAndCleanupServices(runningServices, serviceShutdownTimeout, false)
		}
	}()

	execTimeout := time.Duration(cfg.Tools.Cron.ExecTimeoutMinutes) * time.Minute
	var err error
	cronService, cronEnabled, err := setupCronTool(
		agentLoop,
		msgBus,
		cfg.WorkspacePath(),
		cfg.Agents.Defaults.RestrictToWorkspace,
		execTimeout,
		cfg,
	)
	if err != nil {
		return nil, fmt.Errorf("error setting up cron service: %w", err)
	}
	runningServices.setCronService(cronService)
	if cronEnabled && !forkChild {
		if err = startCronService(cronService); err != nil {
			return nil, fmt.Errorf("error starting cron service: %w", err)
		}
		fmt.Println("✓ Cron service started")
	} else if forkChild {
		// Forked children share the parent's workspace: only the parent runs
		// workspace-scoped schedulers.
		fmt.Println("⚠ Fork child: cron scheduler left stopped")
	} else {
		fmt.Println("⚠ Cron tool disabled; scheduler left stopped so pending jobs are not consumed")
	}

	runningServices.HeartbeatService = heartbeat.NewHeartbeatService(
		cfg.WorkspacePath(),
		cfg.Power.EffectiveHeartbeatInterval(cfg.Heartbeat.Interval),
		cfg.Heartbeat.Enabled && !forkChild,
	)
	runningServices.HeartbeatService.SetBus(msgBus)
	runningServices.HeartbeatService.SetHandler(createHeartbeatHandler(agentLoop))
	if err = runningServices.HeartbeatService.Start(); err != nil {
		return nil, fmt.Errorf("error starting heartbeat service: %w", err)
	}
	if cfg.Heartbeat.Enabled {
		fmt.Println("✓ Heartbeat service started")
	}
	ensureMediaStore(runningServices, cfg)

	runningServices.ChannelManager, err = channels.NewManager(
		cfg,
		msgBus,
		runningServices.MediaStore,
		channels.WithRuntimeEvents(agentLoop.RuntimeEventBus()),
	)
	if err != nil {
		if fms, ok := runningServices.MediaStore.(*media.FileMediaStore); ok {
			fms.Stop()
		}
		return nil, fmt.Errorf("error creating channel manager: %w", err)
	}

	agentLoop.SetChannelManager(runningServices.ChannelManager)
	agentLoop.SetMediaStore(runningServices.MediaStore)

	transcriber := asr.DetectTranscriber(cfg)
	if transcriber != nil {
		agentLoop.SetTranscriber(transcriber)
		logger.InfoCF("voice", "Transcription enabled (agent-level)", map[string]any{"provider": transcriber.Name()})
	}

	enabledChannels := runningServices.ChannelManager.GetEnabledChannels()
	if len(enabledChannels) > 0 {
		fmt.Printf("✓ Channels enabled: %s\n", enabledChannels)
	} else {
		fmt.Println("⚠ Warning: No channels enabled")
	}

	runningServices.authToken = authToken
	if ipc {
		runningServices.HealthServer = health.NewHandler(authToken)
	} else {
		runningServices.HealthServer = health.NewServer(listenResult.ProbeHost, cfg.Gateway.Port, authToken)
	}
	runningServices.HealthServer.RegisterProtectedHandler(mcpStatusPath, mcpStatusHandler(agentLoop))
	runningServices.HealthServer.RegisterProtectedHandler(mcpReconnectPath, mcpReconnectHandler(agentLoop))
	runningServices.HealthServer.RegisterProtectedHandler(subagentsStatusPath, subagentsStatusHandler(agentLoop))
	registerCronHandlers(runningServices.HealthServer, runningServices.getCronService)

	var listenAddr string
	if len(listenResult.Listeners) > 0 {
		listenAddr = listenResult.Listeners[0].Addr().String()
	} else {
		listenAddr = net.JoinHostPort(listenResult.ProbeHost, strconv.Itoa(cfg.Gateway.Port))
	}
	if ipc {
		if len(listenResult.Listeners) != 1 {
			return nil, fmt.Errorf("IPC gateway requires exactly one pre-opened listener")
		}
		runningServices.ChannelManager.SetupIPCServer(listenResult.Listeners[0], runningServices.HealthServer)
	} else {
		runningServices.ChannelManager.SetupHTTPServerListeners(
			listenResult.Listeners,
			listenAddr,
			runningServices.HealthServer,
		)
	}

	if err = runningServices.ChannelManager.StartAll(ctx); err != nil {
		return nil, fmt.Errorf("error starting channels: %w", err)
	}

	if transcriber != nil {
		// Start Voice Agent Orchestrator after channels are ready.
		vaCtx, vaCancel := context.WithCancel(context.Background())
		runningServices.VoiceAgentCancel = vaCancel
		voiceAgent := asr.NewAgent(msgBus, transcriber)
		voiceAgent.Start(vaCtx)
	}

	if ipc {
		fmt.Println("✓ Health endpoints available over local IPC at /health, /ready and /reload (POST)")
	} else {
		healthAddr := net.JoinHostPort(listenResult.ProbeHost, strconv.Itoa(cfg.Gateway.Port))
		fmt.Printf("✓ Health endpoints available at http://%s/health, /ready and /reload (POST)\n", healthAddr)
	}

	stateManager := state.NewManager(cfg.WorkspacePath())
	runningServices.DeviceService = devices.NewService(devices.Config{
		Enabled:    cfg.Devices.Enabled && !forkChild,
		MonitorUSB: cfg.Devices.MonitorUSB,
	}, stateManager)
	runningServices.DeviceService.SetBus(msgBus)
	if err = runningServices.DeviceService.Start(context.Background()); err != nil {
		logger.ErrorCF("device", "Error starting device service", map[string]any{"error": err.Error()})
	} else if cfg.Devices.Enabled {
		fmt.Println("✓ Device event service started")
	}

	return runningServices, nil
}

func stopAndCleanupServices(runningServices *services, shutdownTimeout time.Duration, isReload bool) {
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer shutdownCancel()

	// reload should not stop channel manager
	if !isReload && runningServices.HealthServer != nil {
		runningServices.HealthServer.SetReady(false)
	}
	if !isReload && runningServices.ChannelManager != nil {
		runningServices.ChannelManager.StopAll(shutdownCtx)
	}
	if runningServices.VoiceAgentCancel != nil {
		runningServices.VoiceAgentCancel()
	}
	if runningServices.DeviceService != nil {
		runningServices.DeviceService.Stop()
	}
	if runningServices.HeartbeatService != nil {
		runningServices.HeartbeatService.Stop()
	}
	if cs := runningServices.getCronService(); cs != nil {
		cs.Stop()
	}
	// Reloads keep the media store alive and reconfigure it in place so refs
	// held by in-flight work remain resolvable. Only full shutdown stops it.
	if !isReload && runningServices.MediaStore != nil {
		if fms, ok := runningServices.MediaStore.(*media.FileMediaStore); ok {
			fms.Stop()
		}
	}
}

func mediaCleanerConfig(cfg *config.Config) media.MediaCleanerConfig {
	return media.MediaCleanerConfig{
		Enabled:  cfg.Tools.MediaCleanup.Enabled,
		MaxAge:   time.Duration(cfg.Tools.MediaCleanup.MaxAge) * time.Minute,
		Interval: cfg.Power.ScalePollInterval(time.Duration(cfg.Tools.MediaCleanup.Interval) * time.Minute),
	}
}

// ensureMediaStore creates the media store on first use and reconfigures the
// existing one on subsequent calls (i.e. reloads), preserving all live refs.
func ensureMediaStore(runningServices *services, cfg *config.Config) media.MediaStore {
	cleanerCfg := mediaCleanerConfig(cfg)
	if fms, ok := runningServices.MediaStore.(*media.FileMediaStore); ok && fms != nil {
		fms.Reconfigure(cleanerCfg)
		return fms
	}

	fms := media.NewFileMediaStoreWithCleanup(cleanerCfg)
	fms.Start()
	runningServices.MediaStore = fms
	return fms
}

func shutdownGateway(
	runningServices *services,
	agentLoop *agent.AgentLoop,
	provider providers.LLMProvider,
	msgBus *bus.MessageBus,
	fullShutdown bool,
) {
	publishGatewayEvent(agentLoop, runtimeevents.KindGatewayShutdown, time.Time{}, nil)

	if cp, ok := provider.(providers.StatefulProvider); ok && fullShutdown {
		cp.Close()
	}

	stopAndCleanupServices(runningServices, gracefulShutdownTimeout, false)

	if fullShutdown && msgBus != nil {
		msgBus.Close()
	}

	agentLoop.Stop()
	agentLoop.Close()

	logger.Info("✓ Gateway stopped")
}

func handleConfigReload(
	ctx context.Context,
	al *agent.AgentLoop,
	newCfg *config.Config,
	providerRef *providers.LLMProvider,
	runningServices *services,
	msgBus *bus.MessageBus,
	allowEmptyStartup bool,
	debug bool,
) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	logger.Info("🔄 Config file changed, reloading...")

	newModel := newCfg.Agents.Defaults.ModelName

	logger.Infof(" New model is '%s', recreating provider...", newModel)

	logger.Info("  Stopping all services...")
	stopAndCleanupServices(runningServices, serviceShutdownTimeout, true)

	if err := ctx.Err(); err != nil {
		return err
	}

	newProvider, newModelID, err := createStartupProvider(newCfg, allowEmptyStartup)
	if err != nil {
		logger.Errorf("  ⚠ Error creating new provider: %v", err)
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		logger.Warn("  Attempting to restart services with old provider and config...")
		if restartErr := restartServices(ctx, al, runningServices, msgBus); restartErr != nil {
			logger.Errorf("  ⚠ Failed to restart services: %v", restartErr)
		}
		return fmt.Errorf("error creating new provider: %w", err)
	}

	newCfg.Agents.Defaults.ModelName = providers.DefaultModelRef(newCfg, newModelID)

	reloadCtx, reloadCancel := context.WithTimeout(ctx, providerReloadTimeout)
	defer reloadCancel()

	if err := al.ReloadProviderAndConfig(reloadCtx, newProvider, newCfg); err != nil {
		logger.Errorf("  ⚠ Error reloading agent loop: %v", err)
		if cp, ok := newProvider.(providers.StatefulProvider); ok {
			cp.Close()
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		logger.Warn("  Attempting to restart services with old provider and config...")
		if restartErr := restartServices(ctx, al, runningServices, msgBus); restartErr != nil {
			logger.Errorf("  ⚠ Failed to restart services: %v", restartErr)
		}
		return fmt.Errorf("error reloading agent loop: %w", err)
	}

	*providerRef = newProvider

	if err := ctx.Err(); err != nil {
		return err
	}

	logger.Info("  Restarting all services with new configuration...")
	if err := restartServices(ctx, al, runningServices, msgBus); err != nil {
		logger.Errorf("  ⚠ Error restarting services: %v", err)
		return fmt.Errorf("error restarting services: %w", err)
	}

	logger.Info("  ✓ Provider, configuration, and services reloaded successfully (thread-safe)")

	// Debug mode permanently overrides the config log level to DEBUG.
	if !debug {
		// Update log level last so that reload-related info/warn logs above are not suppressed.
		effectiveLogLevel := config.EffectiveGatewayLogLevel(newCfg)
		logger.SetLevelFromString(effectiveLogLevel)
		logger.Infof("Log level changing from current to %q", effectiveLogLevel)
	}

	return nil
}

func restartServices(
	ctx context.Context,
	al *agent.AgentLoop,
	runningServices *services,
	msgBus *bus.MessageBus,
) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	cfg := al.GetConfig()

	execTimeout := time.Duration(cfg.Tools.Cron.ExecTimeoutMinutes) * time.Minute
	var err error
	cronService, cronEnabled, err := setupCronTool(
		al,
		msgBus,
		cfg.WorkspacePath(),
		cfg.Agents.Defaults.RestrictToWorkspace,
		execTimeout,
		cfg,
	)
	if err != nil {
		return fmt.Errorf("error restarting cron service: %w", err)
	}
	runningServices.setCronService(cronService)
	if cronEnabled {
		if err = startCronService(cronService); err != nil {
			return fmt.Errorf("error restarting cron service: %w", err)
		}
		fmt.Println("  ✓ Cron service restarted")
	} else {
		fmt.Println("  ⚠ Cron tool disabled; scheduler left stopped so pending jobs are not consumed")
	}

	runningServices.HeartbeatService = heartbeat.NewHeartbeatService(
		cfg.WorkspacePath(),
		cfg.Power.EffectiveHeartbeatInterval(cfg.Heartbeat.Interval),
		cfg.Heartbeat.Enabled,
	)
	runningServices.HeartbeatService.SetBus(msgBus)
	runningServices.HeartbeatService.SetHandler(createHeartbeatHandler(al))
	if err = runningServices.HeartbeatService.Start(); err != nil {
		return fmt.Errorf("error restarting heartbeat service: %w", err)
	}
	if cfg.Heartbeat.Enabled {
		fmt.Println("  ✓ Heartbeat service restarted")
	}
	store := ensureMediaStore(runningServices, cfg)
	if runningServices.ChannelManager != nil {
		runningServices.ChannelManager.SetMediaStore(store)
	}
	al.SetMediaStore(store)

	al.SetChannelManager(runningServices.ChannelManager)

	if err = ctx.Err(); err != nil {
		return err
	}
	if err = runningServices.ChannelManager.Reload(ctx, cfg); err != nil {
		return fmt.Errorf("error reload channels: %w", err)
	}
	fmt.Println("  ✓ Channels restarted.")

	enabledChannels := runningServices.ChannelManager.GetEnabledChannels()
	if len(enabledChannels) > 0 {
		fmt.Printf("  ✓ Channels enabled: %s\n", enabledChannels)
	} else {
		fmt.Println("  ⚠ Warning: No channels enabled")
	}

	stateManager := state.NewManager(cfg.WorkspacePath())
	runningServices.DeviceService = devices.NewService(devices.Config{
		Enabled:    cfg.Devices.Enabled,
		MonitorUSB: cfg.Devices.MonitorUSB,
	}, stateManager)
	runningServices.DeviceService.SetBus(msgBus)
	if err := runningServices.DeviceService.Start(context.Background()); err != nil {
		logger.WarnCF("device", "Failed to restart device service", map[string]any{"error": err.Error()})
	} else if cfg.Devices.Enabled {
		fmt.Println("  ✓ Device event service restarted")
	}

	transcriber := asr.DetectTranscriber(cfg)
	al.SetTranscriber(transcriber)
	if transcriber != nil {
		logger.InfoCF("voice", "Transcription re-enabled (agent-level)", map[string]any{"provider": transcriber.Name()})

		// Start Voice Agent Orchestrator on reload
		vaCtx, vaCancel := context.WithCancel(context.Background())
		runningServices.VoiceAgentCancel = vaCancel
		voiceAgent := asr.NewAgent(msgBus, transcriber)
		voiceAgent.Start(vaCtx)
	} else {
		logger.InfoCF("voice", "Transcription disabled", nil)
	}

	// NOTE: PID file is written once at startup and not updated on reload.
	// Changing the gateway listen address requires a full restart.

	return nil
}

func setupConfigWatcherPolling(configPath string, debug bool, interval time.Duration) (chan *config.Config, func()) {
	configChan := make(chan *config.Config, 1)
	stop := make(chan struct{})
	var wg sync.WaitGroup

	wg.Add(1)
	go func() {
		defer wg.Done()

		lastModTime := getFileModTime(configPath)
		lastSize := getFileSize(configPath)

		// A rejected file is retried on every tick (see below), so only log
		// a rejection when it differs from the previous one; otherwise an
		// invalid file would repeat the same error forever.
		var lastRejection string
		reject := func(format string, err error) {
			msg := fmt.Sprintf(format, err)
			if msg == lastRejection {
				return
			}
			lastRejection = msg
			logger.Error(msg)
			logger.Warn("  Using previous valid config")
		}

		if interval <= 0 {
			interval = configWatcherPollInterval
		}
		ticker := time.NewTicker(interval)
		defer ticker.Stop()

		for {
			select {
			case <-ticker.C:
				currentModTime := getFileModTime(configPath)
				currentSize := getFileSize(configPath)

				if !currentModTime.After(lastModTime) && currentSize == lastSize {
					continue
				}

				if debug {
					logger.Debugf("🔍 Config file change detected")
				}

				// Debounce: wait for the write to settle, then re-stat so the
				// watermark reflects the version that is about to be loaded.
				time.Sleep(500 * time.Millisecond)
				currentModTime = getFileModTime(configPath)
				currentSize = getFileSize(configPath)

				newCfg, err := config.LoadConfig(configPath)
				if err != nil {
					reject("⚠ Error loading new config: %v", err)
					continue
				}

				if err := newCfg.ValidateModelList(); err != nil {
					reject("  ⚠ New config validation failed: %v", err)
					continue
				}

				// Advance the watermark only after a successful load, so a
				// partially written or invalid file is retried on the next tick
				// instead of being silently skipped.
				lastModTime = currentModTime
				lastSize = currentSize
				lastRejection = ""

				logger.Info("✓ Config file validated and loaded")

				select {
				case configChan <- newCfg:
				default:
					logger.Warn("⚠ Previous config reload still in progress, skipping")
				}
			case <-stop:
				return
			}
		}
	}()

	stopFunc := func() {
		close(stop)
		wg.Wait()
	}

	return configChan, stopFunc
}

func getFileModTime(path string) time.Time {
	info, err := os.Stat(path)
	if err != nil {
		return time.Time{}
	}
	return info.ModTime()
}

func getFileSize(path string) int64 {
	info, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return info.Size()
}

// startCronService starts the scheduler and surfaces any automatic recovery
// from a corrupt jobs.json, which otherwise would only appear in cron logs.
func startCronService(cronService *cron.CronService) error {
	if err := cronService.Start(); err != nil {
		return err
	}
	if notice := cronService.StoreRecoveryNotice(); notice != "" {
		fmt.Printf("⚠ Warning: %s\n", notice)
		logger.WarnCF("cron", "Cron store recovered", map[string]any{"detail": notice})
	}
	return nil
}

func setupCronTool(
	agentLoop *agent.AgentLoop,
	msgBus *bus.MessageBus,
	workspace string,
	restrict bool,
	execTimeout time.Duration,
	cfg *config.Config,
) (*cron.CronService, bool, error) {
	cronStorePath := filepath.Join(workspace, "cron", "jobs.json")

	cronService := cron.NewCronService(cronStorePath, nil)
	// Pick up hand edits and `picoclaw cron` CLI changes to jobs.json without a restart.
	cronService.SetReloadInterval(cfg.Power.ScalePollInterval(2 * time.Second))
	cronService.SetMaxConcurrent(cfg.Tools.Cron.MaxConcurrent)

	var cronTool *tools.CronTool
	if cfg.Tools.IsToolEnabled("cron") {
		var err error
		cronTool, err = tools.NewCronTool(cronService, agentLoop, msgBus, workspace, restrict, execTimeout, cfg)
		if err != nil {
			return nil, false, fmt.Errorf("critical error during CronTool initialization: %w", err)
		}

		agentLoop.RegisterTool(cronTool)
	}

	if cronTool != nil {
		cronService.SetOnJob(func(job *cron.CronJob) (string, error) {
			// Propagate the failure so the job state records lastStatus=error
			// instead of reporting a broken run as "ok".
			return cronTool.ExecuteJob(context.Background(), job)
		})
	}

	// Without the tool there is no handler: starting the scheduler would only
	// advance schedules and finalize one-time jobs it cannot execute.
	return cronService, cronTool != nil, nil
}

func createHeartbeatHandler(agentLoop *agent.AgentLoop) func(prompt, channel, chatID string) *toolshared.ToolResult {
	return func(prompt, channel, chatID string) *toolshared.ToolResult {
		if channel == "" || chatID == "" {
			channel, chatID = "cli", "direct"
		}

		response, err := agentLoop.ProcessHeartbeat(context.Background(), prompt, channel, chatID)
		if err != nil {
			return toolshared.ErrorResult(fmt.Sprintf("Heartbeat error: %v", err))
		}
		result := heartbeatToolResult(response)
		if result.ForUser != "" {
			// The heartbeat service delivers this reply; its own turn keeps no history.
			agentLoop.RecordDelivered(context.Background(), "heartbeat", channel, chatID, result.ForUser)
		}
		return result
	}
}

// heartbeatToolResult maps the raw heartbeat response into a ToolResult.
// A non-empty response that is not the HEARTBEAT_OK sentinel is a quick task
// answer and must reach the user, so it is returned as a user-facing result.
// Everything else stays silent.
func heartbeatToolResult(response string) *toolshared.ToolResult {
	response = strings.TrimSpace(response)
	if response == "" || response == "HEARTBEAT_OK" {
		return toolshared.SilentResult("Heartbeat OK")
	}
	return toolshared.UserResult(response)
}
