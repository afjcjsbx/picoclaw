package agent

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/ergochat/readline"

	"github.com/afjcjsbx/picoclaw/cmd/picoclaw/internal"
	"github.com/afjcjsbx/picoclaw/pkg/agent"
	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/logger"
	"github.com/afjcjsbx/picoclaw/pkg/media"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
	"github.com/afjcjsbx/picoclaw/pkg/tools"
)

// configureExecSessionPersistence enables the durable exec session store for
// the CLI. Without it, a background command started by an agent (including a
// subagent) is only tracked in memory and becomes an untracked orphan when the
// one-shot process exits. The gateway configures the same store at startup.
func configureExecSessionPersistence() {
	home := internal.GetPicoclawHome()
	storePath := tools.ExecSessionStorePath(home)
	if err := tools.ConfigureExecSessionStore(storePath); err != nil {
		logger.WarnCF("tools", "Exec session persistence is disabled", map[string]any{
			"error": err.Error(),
			"store": storePath,
		})
	}
}

// configureMediaStore creates and starts the media store used by the CLI's
// agent loop. The gateway injects the same store at startup; without it tools
// such as load_image fail with "media store not configured" and inline media
// cannot be resolved for the model.
func configureMediaStore(cfg *config.Config) *media.FileMediaStore {
	store := media.NewFileMediaStoreFromConfig(cfg)
	store.Start()
	return store
}

func agentCmd(opts runOptions, in io.Reader, out io.Writer) error {
	if opts.sessionKey == "" {
		opts.sessionKey = "cli:default"
	}
	if out == nil {
		out = os.Stdout
	}
	format, err := normalizeOutputFormat(opts.outputFormat)
	if err != nil {
		return err
	}
	opts.outputFormat = format
	machineOutput := isMachineOutputFormat(format)
	if machineOutput {
		// Keep stdout reserved for JSON/NDJSON output.
		logger.RedirectConsole(os.Stderr)
	}

	message, err := resolveHeadlessMessage(opts.message, opts.input, in)
	if err != nil {
		return err
	}

	cfg, err := internal.LoadConfig()
	if err != nil {
		return fmt.Errorf("error loading config: %w", err)
	}

	logger.ConfigureFromEnv()
	configureExecSessionPersistence()

	if opts.debug {
		logger.SetLevel(logger.DEBUG)
		if machineOutput {
			fmt.Fprintln(os.Stderr, "🔍 Debug mode enabled")
		} else {
			fmt.Fprintln(out, "🔍 Debug mode enabled")
		}
	}

	if opts.model != "" {
		cfg.Agents.Defaults.ModelName = opts.model
	}
	if opts.maxTurns > 0 {
		cfg.Agents.Defaults.MaxToolIterations = opts.maxTurns
	}
	if opts.noSession {
		cfg.EphemeralSessions = true
	}

	provider, modelID, err := providers.CreateProvider(cfg)
	if err != nil {
		return fmt.Errorf("error creating provider: %w", err)
	}

	// Use the resolved model ID from provider creation, unless the name is a model_list alias
	cfg.Agents.Defaults.ModelName = providers.DefaultModelRef(cfg, modelID)

	msgBus := bus.NewMessageBus()
	defer msgBus.Close()
	agentLoop := agent.NewAgentLoop(cfg, msgBus, provider)
	defer agentLoop.Close()

	mediaStore := configureMediaStore(cfg)
	defer mediaStore.Stop()
	agentLoop.SetMediaStore(mediaStore)

	// Print agent startup info (only for interactive mode)
	startupInfo := agentLoop.GetStartupInfo()
	toolsInfo, ok := startupInfo["tools"].(map[string]any)
	if !ok {
		toolsInfo = nil
	}
	skillsInfo, ok := startupInfo["skills"].(map[string]any)
	if !ok {
		skillsInfo = nil
	}
	logFields := map[string]any{}
	if toolsInfo != nil {
		logFields["tools_count"] = toolsInfo["count"]
	}
	if skillsInfo != nil {
		logFields["skills_total"] = skillsInfo["total"]
		logFields["skills_available"] = skillsInfo["available"]
	}
	logger.InfoCF("agent", "Agent initialized", logFields)

	if message != "" {
		ctx := context.Background()
		return runHeadless(ctx, agentLoop, message, opts.sessionKey, cfg.Agents.Defaults.ModelName, format, out)
	}

	fmt.Fprintf(out, "%s Interactive mode (Ctrl+C to exit)\n\n", internal.Logo)
	interactiveMode(agentLoop, opts.sessionKey, !cfg.EphemeralSessions)

	return nil
}

func interactiveReadlineConfig(prompt string, persistHistory bool) *readline.Config {
	cfg := &readline.Config{
		Prompt:          prompt,
		InterruptPrompt: "^C",
		EOFPrompt:       "exit",
	}
	if persistHistory {
		cfg.HistoryFile = filepath.Join(os.TempDir(), ".picoclaw_history")
		cfg.HistoryLimit = 100
	} else {
		// --no-session must not load or persist input history.
		cfg.HistoryLimit = -1
	}
	return cfg
}

func interactiveMode(agentLoop *agent.AgentLoop, sessionKey string, persistHistory bool) {
	prompt := fmt.Sprintf("%s You: ", internal.Logo)

	rl, err := readline.NewEx(interactiveReadlineConfig(prompt, persistHistory))
	if err != nil {
		fmt.Printf("Error initializing readline: %v\n", err)
		fmt.Println("Falling back to simple input mode...")
		simpleInteractiveMode(agentLoop, sessionKey)
		return
	}
	defer rl.Close()

	for {
		line, err := rl.Readline()
		if err != nil {
			if err == readline.ErrInterrupt || err == io.EOF {
				fmt.Println("\nGoodbye!")
				return
			}
			fmt.Printf("Error reading input: %v\n", err)
			continue
		}

		input := strings.TrimSpace(line)
		if input == "" {
			continue
		}

		if input == "exit" || input == "quit" {
			fmt.Println("Goodbye!")
			return
		}

		ctx := context.Background()
		response, err := agentLoop.ProcessDirect(ctx, input, sessionKey)
		if err != nil {
			fmt.Printf("Error: %v\n", err)
			continue
		}

		fmt.Printf("\n%s %s\n\n", internal.Logo, response)
	}
}

func simpleInteractiveMode(agentLoop *agent.AgentLoop, sessionKey string) {
	reader := bufio.NewReader(os.Stdin)
	for {
		fmt.Print(fmt.Sprintf("%s You: ", internal.Logo))
		line, err := reader.ReadString('\n')
		if err != nil {
			if err == io.EOF {
				fmt.Println("\nGoodbye!")
				return
			}
			fmt.Printf("Error reading input: %v\n", err)
			continue
		}

		input := strings.TrimSpace(line)
		if input == "" {
			continue
		}

		if input == "exit" || input == "quit" {
			fmt.Println("Goodbye!")
			return
		}

		ctx := context.Background()
		response, err := agentLoop.ProcessDirect(ctx, input, sessionKey)
		if err != nil {
			fmt.Printf("Error: %v\n", err)
			continue
		}

		fmt.Printf("\n%s %s\n\n", internal.Logo, response)
	}
}
