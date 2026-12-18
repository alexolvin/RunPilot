package main

import (
	"github.com/spf13/cobra"

	"runpilot/internal/client"
)

// newLsCmd — `runpilot ls [--all] [--json]` (раздел 11 ТЗ).
func newLsCmd() *cobra.Command {
	var all, jsonOut bool
	cmd := &cobra.Command{
		Use:   "ls",
		Short: "Сессии; --all добавляет UNMANAGED и GONE",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			c := newAPIClient()
			path := "/api/v1/sessions"
			if all {
				path += "?all=true"
			}
			var sessions []client.Session
			if _, err := c.Do("GET", path, nil, &sessions); err != nil {
				return err
			}
			if jsonOut {
				return printJSON(sessions)
			}
			rows := make([][]string, 0, len(sessions))
			for _, s := range sessions {
				rows = append(rows, []string{
					s.Name, s.State, nodeIDOf(s), s.TmuxSession, s.PaneID,
					classStr(s.Class), constraintStr(s),
				})
			}
			printTable(
				[]string{"SESSION", "STATE", "HOST", "TMUX", "PANE", "CLASS", "CONSTRAINT"},
				rows)
			return nil
		},
	}
	cmd.Flags().BoolVar(&all, "all", false, "включая UNMANAGED и GONE")
	cmd.Flags().BoolVar(&jsonOut, "json", false, "машиночитаемый вывод")
	return cmd
}

// nodeIDOf — идентичность узла сессии: host:os_user (ТЗ «запуск на узле
// выбранного пользователя»); пустой os_user (старые записи) → host.
func nodeIDOf(s client.Session) string {
	if s.OsUser == "" {
		return s.Host
	}
	return s.Host + ":" + s.OsUser
}

// classStr — класс очереди по номеру (0..4; v0.3.63 шкала по убыванию
// realtime > high > normal > low > batch).
func classStr(class int) string {
	switch class {
	case 0:
		return "realtime"
	case 1:
		return "high"
	case queueClassLow:
		return "low"
	case queueClassBatch:
		return "batch"
	default:
		return "normal"
	}
}

// constraintStr — ограничение (pin:/prefer:сервер).
func constraintStr(s client.Session) string {
	switch s.ConstraintKind {
	case "pin":
		return "pin:" + s.ConstraintServer
	case "prefer":
		return "prefer:" + s.ConstraintServer
	default:
		return ""
	}
}
