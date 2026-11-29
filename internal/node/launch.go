// Воспроизведение «команды для запуска» (раздел постановки в очередь): заряд
// (текст + токены клавиш) из launchcmd воспроизводится узлом атомарно в момент
// dispatch, а не нажатием прямо в терминал. Текст — send-keys -l (побайто),
// клавиши — send-keys. Клавиши по построению из allowlist'а: launchcmd.Parse
// выдаёт только известные токены.
package node

import (
	"context"

	"runpilot/internal/launchcmd"
)

// replayLaunch — выполнить «команду для запуска» на панели по порядку токенов.
// Текст — send-keys -l (побайто), клавиши — tmux send-keys. Возвращает ошибку
// только при сбое tmux-вызова.
func (c *CommandRunner) replayLaunch(ctx context.Context, socket, paneID, cmd string) error {
	for _, t := range launchcmd.Parse(cmd) {
		switch t.Kind {
		case launchcmd.Text:
			if t.Value == "" {
				continue
			}
			if err := c.sendText(ctx, socket, paneID, t.Value); err != nil {
				return err
			}
		case launchcmd.Key:
			if err := c.sendLiteral(ctx, socket, paneID, t.Value); err != nil {
				return err
			}
		}
	}
	return nil
}
