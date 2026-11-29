// Ввод в панель (раздел 13.1 ТЗ, v2): ответ на запрос подтверждения (13.3).
// Только по запросу оператора (R6); текст никуда не сохраняется (R5).
// Вставка задания (KindPaste) и сжатие (KindCompress) убраны в v0.3.1:
// текст задания набирается оператором/тестом напрямую, узел нажимает Enter.
package node

import (
	"context"

	"runpilot/internal/detect"
	"runpilot/internal/proto"
)

// approve — ответ на запрос подтверждения (раздел 13.3 ТЗ, v2): только в
// PROMPT, клавиши варианта из профиля (доверенные, из фикстуры). Панель
// должна выйти из PROMPT за бюджет, иначе APPROVE_NO_EFFECT.
func (c *CommandRunner) approve(ctx context.Context, socket string, m proto.Msg) (*Reply, error) {
	gone := func() (*Reply, error) {
		return &Reply{CmdID: m.CmdID, Result: ResPaneGone}, nil
	}
	info, err := c.paneInfo(ctx, socket, m.PaneID)
	if err != nil {
		return gone()
	}
	if bad := verifyPane(info, m); bad != "" {
		return &Reply{CmdID: m.CmdID, Result: bad, Detail: "pane/sid mismatch"}, nil
	}
	st, _, _, err := capturePane(ctx, c.ex, c.re, info)
	if err != nil {
		return gone()
	}
	if st != detect.Prompt {
		return &Reply{CmdID: m.CmdID, Result: ResApproveNoEffect, Detail: "панель не в PROMPT"}, nil
	}
	var keys []string
	for _, o := range c.profile.ApprovalOptions {
		if o.ID == m.Text {
			keys = o.Keys
			break
		}
	}
	if keys == nil {
		return &Reply{CmdID: m.CmdID, Result: ResApproveNoEffect, Detail: "неизвестный вариант"}, nil
	}
	for _, k := range keys {
		if err := c.sendLiteral(ctx, socket, m.PaneID, k); err != nil {
			return nil, err
		}
	}
	for i := 0; i < approvePoll; i++ {
		c.sleep(approveSettle)
		st, _, _, err := capturePane(ctx, c.ex, c.re, info)
		if err != nil {
			return gone()
		}
		if st != detect.Prompt {
			return &Reply{CmdID: m.CmdID, Result: ResApproved}, nil
		}
	}
	return &Reply{CmdID: m.CmdID, Result: ResApproveNoEffect}, nil
}
