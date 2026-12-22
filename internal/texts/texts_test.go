package texts

import (
	"testing"

	"runpilot/internal/model"
)

// allIneligible — ВСЕ коды ineligible_reason: приложение А базового ТЗ
// (pause…held_ok) + раздел 3.3 v2 (emergency…key_missing). CONTROL W4:
// каждый код обязан иметь why.text (подпись), а не сырой код.
var allIneligible = []string{
	model.ReasonPause, model.ReasonNotBefore, model.ReasonAfterWait,
	model.ReasonStaleSnapshot, model.ReasonNotIdle, model.ReasonOperatorTyping,
	model.ReasonWaitUI, model.ReasonPinMismatch, model.ReasonPinDown,
	// v0.3.68 (ТЗ 2.5): pin на сервере на паузе / без загруженной модели.
	model.ReasonPinPaused, model.ReasonPinModelOff,
	model.ReasonPreferWait, model.ReasonAccept, model.ReasonCooldown,
	model.ReasonExternal, model.ReasonNoUpServer, model.ReasonNodeDrain,
	model.ReasonHeldOK,
	// раздел 3.3 v2.
	model.ReasonEmergency, model.ReasonSafeMode, model.ReasonServerDisabled,
	model.ReasonServerQuarantine, model.ReasonModelProblem, model.ReasonKeyMissing,
}

// allHold — ВСЕ коды hold_reason: базовые (EMPTY_INPUT…PIN_UNAVAILABLE) +
// раздел 3.3 v2 (AGENT_EXITED, EMERGENCY).
var allHold = []model.HoldReason{
	model.HoldEmptyInput, model.HoldStartNotConfirmed, model.HoldRequeueLimit,
	model.HoldPaneUnknown, model.HoldNodeLost, model.HoldNodeDrain,
	model.HoldOperator, model.HoldUpstream4XX, model.HoldDependencyFailed,
	model.HoldPinUnavailable,
	// раздел 3.3 v2.
	model.HoldAgentExited, model.HoldEmergency,
}

// allGone — ВСЕ коды gone_reason (v0.3.68, ТЗ 1.7). CONTROL W4: каждый
// код обязан иметь подпись (why.text), а не сырой код.
var allGone = []model.GoneReason{
	model.GoneOwner, model.GonePaneGone, model.GoneUnmanaged, model.GoneCrash,
	model.GoneClientLost, model.GoneDone, model.GoneProbe,
}

// TestWhyTextAllCodes — why.text для каждого кода ineligible_reason
// (приложение А базового ТЗ и раздел 3.3) и hold_reason: подпись
// непустая и не совпадает с кодом (то есть реально отображается текст).
func TestWhyTextAllCodes(t *testing.T) {
	for _, code := range allIneligible {
		got := IneligibleLabel(code)
		if got == "" {
			t.Errorf("ineligible %q: why.text пуст", code)
			continue
		}
		if got == code {
			t.Errorf("ineligible %q: why.text = коду (нет подписи)", code)
		}
	}
	for _, hr := range allHold {
		got := HoldLabel(hr)
		if got == "" {
			t.Errorf("hold %q: why.text пуст", hr)
			continue
		}
		if got == string(hr) {
			t.Errorf("hold %q: why.text = коду (нет подписи)", hr)
		}
	}
	for _, g := range allGone {
		got := GoneLabel(g)
		if got == "" {
			t.Errorf("gone %q: why.text пуст", g)
			continue
		}
		if got == string(g) {
			t.Errorf("gone %q: why.text = коду (нет подписи)", g)
		}
	}
}

// TestMetaWhyMapsComplete — meta (GET /api/v1/meta) несёт подписи для
// ВСЕХ кодов: ineligible и hold_reasons (клиент рисует why.text из meta,
// не из кода).
func TestMetaWhyMapsComplete(t *testing.T) {
	d := Meta("test", "NORMAL")
	for _, code := range allIneligible {
		if _, ok := d.Ineligible[code]; !ok {
			t.Errorf("meta.ineligible нет кода %q", code)
		}
	}
	for _, hr := range allHold {
		if _, ok := d.HoldReasons[string(hr)]; !ok {
			t.Errorf("meta.hold_reasons нет кода %q", hr)
		}
	}
	for _, g := range allGone {
		if _, ok := d.GoneReasons[string(g)]; !ok {
			t.Errorf("meta.gone_reasons нет кода %q", g)
		}
	}
}

// TestServerStateLabels — подписи отображаемых состояний сервера (3.2).
// v0.3.68 (ТЗ 2.1/2.2): DRAINING заменён на MODEL_OFF.
func TestServerStateLabels(t *testing.T) {
	d := Meta("test", "NORMAL")
	for _, code := range []string{"UP", "PAUSED", "MODEL_OFF", "QUARANTINED", "DOWN",
		"MODEL_PROBLEM", "KEY_MISSING", "DISABLED", "REMOVING"} {
		found := false
		for _, e := range d.Servers {
			if e.Code == code && e.Label != "" {
				found = true
			}
		}
		if !found {
			t.Errorf("meta.servers нет подписи состояния %q", code)
		}
	}
}
