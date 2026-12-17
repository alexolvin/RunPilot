package config

import "runpilot/internal/model"

// defaultDirsMax — web.dirs_max по умолчанию (13 ТЗ). Единственный источник
// числа: DirsMaxOrDefault применяет его, если в конфиге значение <= 0
// (минимальный конфиг узла без web-секции: DirsMax=0 → иначе dirs[:0] пуст).
const defaultDirsMax = 100

// Defaults — единственные значения по умолчанию (раздел 13 ТЗ).
// В остальном коде дублировать эти числа запрещено (строгое правило 2).
func Defaults() *Config {
	return &Config{
		Coordinator: Coordinator{
			Bind: "127.0.0.1",
			// Петля, частные сети и Tailscale CGNAT (раздел 13).
			AllowCIDRs: []string{
				"127.0.0.0/8",
				"10.0.0.0/8",
				"172.16.0.0/12",
				"192.168.0.0/16",
				"203.0.113.99/10",
			},
			GatewayPort:      8787,
			APIPort:          8788,
			GatewayURL:       "http://127.0.0.1:8787",
			TokenEnv:         "RUNPILOT_TOKEN",
			DBPath:           "~/.local/share/runpilot/runpilot.db",
			ShutdownGraceSec: 30,
			// v2 (раздел 2.3): повтор привязки + встроенный узел.
			BindRetrySec: 5,
			BindAlertMin: 10,
			HeartbeatSec: 5,
			DistDir:      "~/.local/share/runpilot/dist",
			EmbeddedNode: true,
		},
		Scheduler: Scheduler{
			TickMS:             500,
			AgingSec:           900,
			PreferWaitSec:      300,
			PinUnavailableSec:  120,
			AffinityTTLSec:     900,
			ResumeBackoffSec:   30,
			AutoRequeueMax:     3,
			SnapshotMaxAgeSec:  5,
			DispatchStableSec:  3,
			ExternalConfirmSec: 3,
			CooldownSec:        2,
			RecoveryWindowSec:  15,
		},
		Dispatch: Dispatch{
			NodeReplyTimeoutSec: 5,
			StartConfirmSec:     20,
			ResumeKeyDelayMS:    150,
			BudgetP95MS:         1500,
		},
		Turn: Turn{
			DoneQuietSec:         5,
			DoneStableSec:        5,
			ToolHoldMaxSec:       900,
			ApprovalHoldMaxSec:   600,
			UnknownMaxSec:        60,
			NodeLostReleaseSec:   120,
			NodeLostGoneSec:      600,
			AutoEnqueueStableSec: 20,
			KillGraceSec:         10,
		},
		Gateway: Gateway{
			HoldMaxSec:           3600,
			MaxBodyMB:            128,
			MaxBufferedMB:        1024,
			RetryAfterSec:        30,
			MaxInflight:          256,
			ReadHeaderTimeoutSec: 30,
		},
		Monitor: Monitor{
			HealthIntervalSec:  5,
			HealthTimeoutSec:   8,
			HealthDownAfter:    4,
			HealthUpAfter:      2,
			HealthSlowSec:      2,
			MetricsIntervalSec: 2,
			MetricsTimeoutSec:  5,
			RateWindowSec:      10,
			HistoryWindowMin:   10,
			ModelsRefreshSec:   60,
			DiskFreeMinMB:      1024,
			DiskCheckSec:       300,
			SafeProbeSec:       10,
		},
		Limits: Limits{
			MaxSessionsPerNode:   32,
			MaxQueueLength:       256,
			MaxPaneSnapshotBytes: 131072,
			TokenMinLen:          16,
		},
		Web: Web{
			Bind:                    "127.0.0.1",
			Port:                    8790,
			PublicURL:               "http://127.0.0.1:8790",
			SessionTTLDays:          14,
			LoginRatePerMin:         10,
			ServerMetricsIntervalMS: 2000,
			PasteVerifySec:          10,
			PasteMaxKB:              64,
			SpawnReadySec:           5,
			DirsMax:                 defaultDirsMax,
			SSEReplay:               200,
			SSEClientsMax:           20,
			UndoSec:                 10,
			PageSize:                50,
			IdempotencyTTLSec:       300,
			ProbeTimeoutSec:         5,
			NodeOpTimeoutSec:        5,
			UpdateTimeoutSec:        15,
		},
		Servers: nil,
		Profiles: Profiles{
			Qwen: ProfileQwen{
				ModelAlias:       "qwen3.6-27b",
				ClientTimeoutSec: 5400,
			},
		},
		Notify: Notify{
			Telegram: Telegram{
				BotTokenEnv:    "RUNPILOT_TG_TOKEN",
				Token:          "",
				RemindEveryMin: 15,
				ChatIDs:        nil,
				MinTurnSec:     60,
				Kinds: model.NotifyKinds, // все 11 видов (v0.3.10: +STUCK_SESSION)
				Targets:             nil,
				AllowedUserIDs:      nil,
				QueueWaitWarnSec:    600,
				ExternalHoldWarnSec: 900,
			},
			Alerts: Alerts{
				QueueWaitMin:         10,
				WaitUISec:            300,
				PromptRemindMin:      15,
				StaleSnapshotWarnSec: 60,
			},
		},
		Retention: Retention{
			RequestsDays:      30,
			EventsDays:        30,
			GoneSessionsDays:  7,
			AuditDays:         90,
			NotificationsDays: 30,
			ExternalDays:      7,
		},
		Client: Client{
			Coordinator: "http://127.0.0.1:8788",
			TokenEnv:    "RUNPILOT_TOKEN",
		},
		Node: Node{
			Host:                "",
			TmuxSockets:         []string{"default"},
			ScanIntervalSec:     2,
			PulseIntervalSec:    3,
			GPU:                 "none",
			GPUServer:           "",
			OfflineAfterSec:     30,
			HealthIntervalSec:   15,
			ProjectRootsDefault: []string{"~"},
			ProjectDirMatch:     "",
			StateDir:            "~/.local/share/runpilot/node",
			ProxyMetricsURL:     "",
			ProxyAccessLog:      "",
			ProxyServer:         "",
			ProxyWindowSec:      300,
			Tests: NodeTests{
				AllowedDirs: []string{},
				Socket:      "rp-test",
			},
		},
		Faults: Faults{
			WindowSec:       300,
			QuarantineCount: 3,
			QuarantineSec:   300,
			FlapCount:       5,
			FlapWindowSec:   600,
		},
		Enroll: Enroll{
			TokenTTLMin:        60,
			UpdateRetryMin:     5,
			SelftestTimeoutSec: 30,
		},
		External: External{
			Detect:       true,
			KillGraceSec: 5,
		},
		Jobs: Jobs{
			HeartbeatSec:        15,
			HeartbeatTimeoutSec: 45,
			WaitMaxDefaultSec:   3600,
			Slots:               4,
		},
		Backup: Backup{
			DailyAtUTC: "03:00",
			Keep:       7,
		},
		Media: Media{
			// N картинок в P-many-image = model.chatCompression.
			// screenshotTriggerThreshold Qwen Code (максимум, который шлёт кодер).
			ProbeManyImages: 20,
		},
		Relay: Relay{
			ReportKeywords:       []string{"готово", "отчёт", "отчет"},
			TerminalMarkerRegex:  `^\s*◆\x{FE0E}?\s`,
			AgentBlockRegex:      `(?i)агенту`,
			FreeTextLabels:       []string{"Type something...", "Введите что-то...", "Иной ответ"},
			StopWord:             "RUNPILOT_STOP",
			RecordingSettleMS:    1500,
			RecordingWaitMaxSec:  30,
			ScrollbackLines:      3000,
			AttachMaxFiles:       5,
			AttachMaxKB:          512,
			UploadTimeoutSec:     60,
			SendTemplate:         "{{.Report}}",
			QuestionTemplate:     "Агент ждёт выбора.\n{{range .Questions}}Вопрос {{.N}}: {{.Text}}\n{{range .Options}}{{.N}}. {{.Label}} — {{.Description}}\n{{end}}{{.FreeN}}. Свой вариант (текстом)\n{{end}}",
			OversizeNoteTemplate: "Файл {{.Name}} не приложен: {{.KB}} КБ больше лимита {{.LimitKB}} КБ.",
			MinSendIntervalSec:   30,
			SendConfirmSec:       20,
			AnswerTimeoutMin:     45,
			AnswerStableSec:      5,
			InputWaitSec:         120,
			MaxAutoCycles:        30,
		},
		LlmAssist: LlmAssist{
			Class:         "default",
			MaxTokens:     512,
			TimeoutSec:    60,
			MaxInputKB:    64,
			MinQuoteChars: 8,
		},
		Watchdog: Watchdog{
			StuckSec: 120,
		},
		Browser: Browser{
			ChromePath:         "/usr/bin/google-chrome",
			XvfbPath:           "/usr/bin/Xvfb",
			Display:            ":77",
			Screen:             "1440x900x24",
			ProfileDir:         "~/.local/share/runpilot/browser",
			MaxTabs:            8,
			Proxy:              "",
			Headless:           false,
			PageLoadTimeoutSec: 60,
			IdleStopMin:        30,
			ViewJPEGQuality:    70,
			ViewMaxWidth:       1440,
			ViewIdleCloseMin:   15,
		},
		Log: Log{
			Path:    "~/.local/share/runpilot/coordinator.log",
			MaxMB:   10,
			Backups: 3,
		},
	}
}

// DirsMaxOrDefault — web.dirs_max или дефолт, если значение <= 0. Минимальный
// конфиг узла без web-секции даёт DirsMax=0 → без этого listDirs резал dirs до
// dirs[:0] (пустой список каталогов).
func (w Web) DirsMaxOrDefault() int {
	if w.DirsMax > 0 {
		return w.DirsMax
	}
	return defaultDirsMax
}
