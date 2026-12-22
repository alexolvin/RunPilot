package node

// Управление моделью сервера скриптом vllm (фаза 1 объединения RunPilot и
// скрипта vllm, владелец 2026-12-14): координатор шлёт KindVllmControl, узел
// исполняет фиксированные команды /usr/local/bin/vllm (раздел 10 ТЗ — без
// оболочки): профиль start валидируется по локальному /opt/vllm/config.yaml,
// минуты autostop — диапазоном, action — списком действий. Данные координатора
// не попадают в аргументы как есть.
//
// Скрипт и конфиг живут на машине сервера (узлы RunPilot стоят на обеих
// серверах и входят в группу docker — start/stop/status работают без sudo);
// autostop требует root: повтор через sudo -n по прецеденту nvidia-smi
// (gpu.go) — узкое sudoers-правило на машине с картами.

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"runpilot/internal/model"
	"runpilot/internal/proto"
)

// Пути vllm-управления (переменные — подмена в тестах; таймауты и потолок
// autostop — константы internal/node/consts.go, таблица R2).
var (
	vllmScript     = "/usr/local/bin/vllm"
	vllmAutostop   = "/opt/club3090-local/vllm-autostop"
	vllmConfigPath = "/opt/vllm/config.yaml"
	vllmStateDir   = "/opt/vllm/state"
	// Фаза 2: дисплей watchdog autostop — флаг минут и имя юнита (читаются
	// без root: флаг пишет root, но права на чтение у всех; systemctl
	// is-active root не требует).
	vllmAutostopFlag    = "/run/vllm-autostop/enabled"
	vllmAutostopService = "vllm-autostop.service"
	// Предложение C: журнал гейта узла — источник времени последнего
	// запроса (access.log пишет гейт на той же машине).
	vllmGateLog = "/var/log/vllm-gate/access.log"
)

// vllmConfigValue — значение ключа верхнего уровня config.yaml узла;
// nil — ключа нет (ошибка только на чтении/разборе файла).
//
// Разбор через дерево yaml.Node: конфиг сервера содержит дублирующийся ключ
// профиля (python-yaml на сервере берёт последний — узел не должен на этом
// падать), обход узлов собирает ключи без ошибки дублей.
func vllmConfigValue(name string) (*yaml.Node, error) {
	data, err := os.ReadFile(vllmConfigPath)
	if err != nil {
		return nil, err
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	root := &doc
	if root.Kind == yaml.DocumentNode && len(root.Content) > 0 {
		root = root.Content[0]
	}
	for i := 0; i+1 < len(root.Content); i += yamlPairStep {
		if root.Content[i].Value == name {
			return root.Content[i+1], nil
		}
	}
	return nil, nil
}

// vllmConfigScalar — значение вложенного ключа узла yaml.Node
// (parent[ key ] → строка); "" — ключа нет.
func vllmConfigScalar(parent *yaml.Node, key string) string {
	if parent == nil {
		return ""
	}
	for j := 0; j+1 < len(parent.Content); j += yamlPairStep {
		if strings.TrimSpace(parent.Content[j].Value) == key {
			return strings.TrimSpace(parent.Content[j+1].Value)
		}
	}
	return ""
}

// vllmProfiles — имена профилей из config.yaml узла (без дублей; повторные
// имена отсеиваются — список для UI).
func vllmProfiles() ([]string, error) {
	prof, err := vllmConfigValue("profiles")
	if err != nil {
		return nil, err
	}
	var names []string
	seen := map[string]bool{}
	if prof != nil {
		for j := 0; j+1 < len(prof.Content); j += yamlPairStep {
			name := strings.TrimSpace(prof.Content[j].Value)
			if name != "" && !seen[name] {
				seen[name] = true
				names = append(names, name)
			}
		}
	}
	sort.Strings(names)
	return names, nil
}

// vllmGateUpstream — адрес апстрима vLLM из config.yaml (gate.upstream,
// например "127.0.0.1:8005"). Тот же адрес, куда шлёт запросы гейт
// (deploy/vllm-gate.py): состояние модели определяется мимо гейта.
func vllmGateUpstream() string {
	gate, err := vllmConfigValue("gate")
	if err != nil {
		return ""
	}
	return vllmConfigScalar(gate, "upstream")
}

// vllmProfileContainer — имя docker-контейнера профиля
// (profiles.<имя>.container); "" — поля в конфиге нет.
func vllmProfileContainer(profile string) string {
	prof, err := vllmConfigValue("profiles")
	if err != nil {
		return ""
	}
	if prof == nil {
		return ""
	}
	for j := 0; j+1 < len(prof.Content); j += yamlPairStep {
		if strings.TrimSpace(prof.Content[j].Value) != profile {
			continue
		}
		return vllmConfigScalar(prof.Content[j+1], "container")
	}
	return ""
}

// vllmActiveProfile — активный профиль узла (файл state/default, пишет
// скрипт start); "" — файла нет (скрипт ещё не запускался).
func vllmActiveProfile() string {
	data, err := os.ReadFile(filepath.Join(vllmStateDir, "default"))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// vllmControl — команда координатора KindVllmControl (фаза 1): status —
// профили+активный+вывод скрипта status; start/stop — переключение модели
// (простой = перезагрузка модели); autostop — автовыключение машины при
// простое (0 — выключить). Отказ — VLLM_FAILED с текстом в Detail.
func (n *Node) vllmControl(ctx context.Context, m proto.Msg) (*Reply, error) {
	rep, err := n.vllmAction(ctx, m)
	if rep != nil {
		rep.CmdID = m.CmdID
	}
	return rep, err
}

func (n *Node) vllmAction(ctx context.Context, m proto.Msg) (*Reply, error) {
	switch m.VllmAction {
	case "status":
		return n.vllmStatus(ctx)
	case "start":
		return n.vllmStart(ctx, m.VllmProfile)
	case "stop":
		return n.vllmStop(ctx)
	case "autostop":
		return n.vllmAutostop(ctx, m.VllmMinutes)
	default:
		return &Reply{Result: proto.ResVllmFailed,
			Detail: "неизвестное действие: " + m.VllmAction}, nil
	}
}

// vllmStatus — профили и активный профиль из файлов узла + вывод скрипта
// status (контейнер, gate, порт).
func (n *Node) vllmStatus(ctx context.Context) (*Reply, error) {
	cctx, cancel := context.WithTimeout(ctx, vllmTimeoutShort)
	defer cancel()
	profiles, err := vllmProfiles()
	if err != nil {
		return &Reply{Result: proto.ResVllmFailed, Detail: err.Error()}, nil
	}
	out, err := n.ex.Output(cctx, vllmScript, "status")
	if err != nil {
		return &Reply{Result: proto.ResVllmFailed,
			Detail: execDetail(out, err)}, nil
	}
	minutes, service := n.vllmAutostopState(cctx)
	return &Reply{Result: proto.ResVllmOK,
		VllmProfiles:        profiles,
		VllmActive:          vllmActiveProfile(),
		VllmStatus:          strings.TrimSpace(string(out)),
		VllmAutostopMinutes: minutes,
		VllmAutostopService: service,
		VllmLastRequestTs:   vllmLastRequest()}, nil
}

// vllmLastRequest — unix-время последнего POST в access.log гейта узла
// (предложение C): читается хвост файла (64 KiB), строки обходятся с конца,
// берётся последний POST — инференс (пробы RunPilot — GET, таймер autostop не
// продлевают и в телеметрии не считаются). Время в журнале — локальное без
// смещения (гейт: datetime.now().isoformat); парсится в локальной зоне узла
// (гейт и узел — одна машина) → epoch: координатор и браузер считают
// от него независимо от своих часовых поясов. 0 — журнала нет или POST'ов нет.
func vllmLastRequest() int64 {
	data, err := readTail(vllmGateLog, vllmGateLogTail)
	if err != nil {
		return 0
	}
	lines := strings.Split(string(data), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		fields := strings.Fields(lines[i])
		if len(fields) < vllmLogFieldsMin || fields[vllmLogMethodIdx] != "POST" {
			continue
		}
		ts, err := time.ParseInLocation(vllmLogTimeLayout, fields[0], time.Local)
		if err != nil {
			return 0
		}
		return ts.Unix()
	}
	return 0
}

// vllmAutostopState — состояние watchdog autostop для дисплея (фаза 2):
// минуты из флага /run/vllm-autostop/enabled (скрипт пишет минуты при
// arm'е; флага нет либо «0»/мусор — выключен) и systemctl is-active юнита.
// exec-ошибка systemctl не считается отказом: статус-скрипта уже получен,
// дисплей обязан ответить даже без юнита.
func (n *Node) vllmAutostopState(cctx context.Context) (int, string) {
	minutes := 0
	if data, err := os.ReadFile(vllmAutostopFlag); err == nil {
		if v, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil && v > 0 {
			minutes = v
		}
	}
	out, _ := n.ex.Output(cctx, "systemctl", "is-active", vllmAutostopService)
	service := strings.TrimSpace(string(out))
	if service == "" {
		service = "unknown"
	}
	return minutes, service
}

// vllmFactCheck — исход start/stop определяется фактом, а не кодом скрипта
// (ТЗ v0.3.68 3.4): скрипт может выйти с кодом 0, не тронув контейнер (V6 —
// «vllm stop без доступа к docker» завершался нулём). stop — факт обязан
// быть UNLOADED, start — LOADING или LOADED; иначе VLLM_FAILED, а факт и его
// пояснение уходят в Detail (на страницу сервера).
func (n *Node) vllmFactCheck(ctx context.Context, action string) *Reply {
	fact, detail := n.vllmModelFact(ctx)
	ok := false
	wanted := "UNLOADED"
	switch action {
	case "stop":
		ok = fact == model.ModelUnloaded
	case "start":
		wanted = "LOADING или LOADED"
		ok = fact == model.ModelLoading || fact == model.ModelLoaded
	}
	if ok {
		return &Reply{Result: proto.ResVllmOK}
	}
	rep := &Reply{Result: proto.ResVllmFailed,
		Detail: "факт: " + string(fact) + " (ожидалось " + wanted + ")"}
	if detail != "" {
		rep.Detail += " — " + detail
	}
	return rep
}

// vllmStart — запустить профиль скрипта (профиль сверяется с config.yaml
// узла: неизвестный — отказ, вызова скрипта нет). VLLM_OK — только после
// проверки факта: контейнер активного профиля запущен (LOADING/LOADED).
func (n *Node) vllmStart(ctx context.Context, profile string) (*Reply, error) {
	profiles, err := vllmProfiles()
	if err != nil {
		return &Reply{Result: proto.ResVllmFailed, Detail: err.Error()}, nil
	}
	known := false
	for _, p := range profiles {
		if p == profile {
			known = true
			break
		}
	}
	if !known {
		return &Reply{Result: proto.ResVllmFailed,
			Detail: "профиль не найден в config.yaml узла: " + profile}, nil
	}
	cctx, cancel := context.WithTimeout(ctx, vllmTimeoutLong)
	defer cancel()
	out, err := n.ex.Output(cctx, vllmScript, "start", profile)
	if err != nil {
		return &Reply{Result: proto.ResVllmFailed, Detail: execDetail(out, err)}, nil
	}
	return n.vllmFactCheck(ctx, "start"), nil
}

// vllmStop — остановить vLLM и освободить порт скриптом stop. VLLM_OK —
// только после проверки факта: контейнер активного профиля не работает
// (UNLOADED); скрипт сам проверяет это же (ТЗ 3.3), узел перепроверяет
// независимо — код 0 ничего не гарантирует.
func (n *Node) vllmStop(ctx context.Context) (*Reply, error) {
	cctx, cancel := context.WithTimeout(ctx, vllmTimeoutLong)
	defer cancel()
	out, err := n.ex.Output(cctx, vllmScript, "stop")
	if err != nil {
		return &Reply{Result: proto.ResVllmFailed, Detail: execDetail(out, err)}, nil
	}
	return n.vllmFactCheck(ctx, "stop"), nil
}

// vllmAutostop — автовыключение машины при простое (минуты; 0 — выключить).
// Скрипт vllm-autostop сам вызывает sudo внутри: узел пробует прямой вызов,
// при отказе повторяет через sudo -n (обе причины — в Detail при двойном
// отказе, прецедент gpu.go).
func (n *Node) vllmAutostop(ctx context.Context, minutes int) (*Reply, error) {
	arg := "off"
	if minutes != 0 {
		if minutes < 0 || minutes > vllmMaxAutostopMin {
			return &Reply{Result: proto.ResVllmFailed,
				Detail: "минуты autostop вне диапазона 0.." +
					strconv.Itoa(vllmMaxAutostopMin)}, nil
		}
		arg = strconv.Itoa(minutes)
	}
	cctx, cancel := context.WithTimeout(ctx, vllmTimeoutShort)
	defer cancel()
	out, err := n.ex.Output(cctx, vllmAutostop, arg)
	if err == nil {
		return &Reply{Result: proto.ResVllmOK}, nil
	}
	detail := execDetail(out, err)
	sout, serr := n.ex.Output(cctx, "sudo", append([]string{"-n", vllmAutostop}, arg)...)
	if serr == nil {
		return &Reply{Result: proto.ResVllmOK}, nil
	}
	return &Reply{Result: proto.ResVllmFailed,
		Detail: detail + "; sudo -n: " + execDetail(sout, serr)}, nil
}
