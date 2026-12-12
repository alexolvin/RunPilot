# Принципы построения интерфейса RunPilot

Документ описывает единые паттерны UI, которые должны соблюдаться на всех
страницах. Цель — визуальная и структурная консистентность.

## 1. Типографика

| Элемент | Шрифт | Размер | Weight |
|---------|-------|--------|--------|
| Заголовок страницы (`.detail-title`) | `--font-display` (Manrope) | `--font-size-xl` (22px) | 700 |
| Название карточки сессии/шлюза (`.sc-name`) | `--font-ui` (IBM Plex Sans) | `--font-size-xl` (22px) | 700 |
| Кнопка «Назад» (`.btn--back`) | `--font-ui` (IBM Plex Sans) | `--font-size-lg` (18px) | 600 |
| Заголовок секции (`.section-title`) | `--font-ui` | `--font-size-md` (15px) | 600 |
| Основной текст, кнопки, инпуты | `--font-ui` | `--font-size-md` (15px) | 400–500 |
| Значения свойств (`.sc-dl dd`) | `--font-ui` | `--font-size-sm` (14px) | 500 |
| Подписи, метки полей (`.field-label`, `.sc-note`) | `--font-ui` | `--font-size-sm` (14px) | 400 |
| Мелкий текст, бейджи, чипы | `--font-ui` | `--font-size-xs` (13px) | 400 |
| Моноширинный текст (код, команды, ключ API, примеры) | `--font-mono` (IBM Plex Mono) | `--font-size-sm` (14px) | 400 |

Правило строки шапки карточки (владелец 2026-12-07): в `.sc-head` — один
шрифт (`--font-ui`); название (`.sc-name`) выделяется жирным, остальное
(кнопка «Назад», метаданные) — тот же шрифт. Моноширинный — только код и
команды (`.sc-dl dd` с `class="mono"`, `pre`, `code`).

## 2. Навигация «Назад»

- **Всегда** используется `<Button variant="back">` с единым текстом
  `'< Назад'` / `'< Back'` (владелец 2026-12-07: подпись не зависит от
  раздела — «Back» везде).
- Размещается в первой строке `sc-head` или над `detail-head`.
- Класс `.btn--back`: 18px, weight 600, muted цвет, hover — surface-muted.

## 3. Структура страницы

### Список (главная страница раздела)
```
<div class="page">
  <карточки / строки>
</div>
```

### Детальная (session, server, api-session)
```
<div class="page session-card">
  <div class="sc-head">          ← назад + название + бейдж (один шрифт)
    <Button variant="back">
    <div class="sc-title"><span class="sc-name">…</span> <Badge>…</Badge></div>
  </div>
  <div class="sc-body">          ← две колонки (sc-left + sc-right)
    <div class="sc-left sc-col">  ← данные, метрики, примеры
    <div class="sc-right sc-col"> ← настройки, формы, действия
  </div>
  <div class="sc-actions sc-actions--row">  ← нижние кнопки
</div>
```

### Сервер (detail-head)
```
<div class="page">
  <div><Button variant="back">…</Button></div>
  <div class="detail-head card">  ← точка + название + бейджи
  <div class="stat-grid">         ← метрики
  <Section>…</Section>            ← динамика, лог, прокси
  <div class="detail-actions">    ← кнопки действий
</div>
```

## 4. Секции

- `<Section title="…" count={n}>` — карточка с заголовком и опциональным счётчиком.
- Пустая секция: `<SectionEmpty text="…" />` — dashed border, muted текст.
- Внутри секции: `sc-dl` (описание), `sc-note` (подсказка), `api-form` (форма).

## 5. Формы

### Поле
```html
<label class="field">
  <span class="field-label">Название</span>
  <input class="input" … />
</label>
```

### Строка полей (два рядом)
```html
<div class="api-form-row">
  <label class="field">…</label>
  <label class="field">…</label>
</div>
```

### Чекбокс
```html
<label class="field api-check">
  <input type="checkbox" … />
  <span class="field-label">Подпись</span>
</label>
```

### Ползунок (slider)
```html
<div class="field">
  <span class="field-label">Приоритет</span>
  <div class="slider-row">
    <input type="range" class="slider" min="1" max="9" value="…" onInput="…" />
    <span class="slider-value mono">…</span>
  </div>
</div>
```
Используется для числовых значений с ограниченным диапазоном (приоритет, токены).

### Select
```html
<select class="input" value="…" onChange="…">
  <option value="…">…</option>
</select>
```

## 6. Кнопки

| Вариант | Класс | Применение |
|---------|-------|-----------|
| `primary` | `.btn--primary` | Главное действие (Сохранить, Создать) |
| `secondary` | `.btn--secondary` | Второстепенное (Закрыть, Редактировать) |
| `danger` | `.btn--danger` | Опасное действие (Удалить, Drain) |
| `danger-fill` | `.btn--danger-fill` | Опасное залитое (Подтвердить удаление) |
| `text` | `.btn--text` | Текстовое действие без рамки |
| `back` | `.btn--back` | Навигация назад (18px, 600) |

Нижняя строка действий: `.sc-actions--row` — flex, nowrap, кнопки `flex:1`.

## 7. Бейджи и статусы

- `<Badge tone={color} label="…" dot />` — статус с точкой.
- Цвета статусов: `stateColorVar(state)` → CSS variable.
- Чипы слотов: `.slot-chip` с `data-state` для цветов.

## 8. Диалоги

- `<Dialog title="…" onClose={…} footer={…}>` — модальное окно.
- Подтверждение опасного действия: обязательно через Dialog с `danger-fill` кнопкой.
- Toast: `actions.addToast({kind: 'info'|'success'|'error', text})`.

## 9. Цвета (только через переменные)

- Акцент: `var(--color-accent)` (teal).
- Поверхность: `var(--color-surface)`, `var(--color-surface-muted)`.
- Граница: `var(--color-border)`.
- Текст: `var(--color-text)`, `var(--color-text-muted)`.
- Семантика: `--color-success`, `--color-warning`, `--color-danger`, `--color-attention`, `--color-info`.
- Запрещено: `#hex`, `rgb()`, `hsl()` в компонентах (только в `tokens.css`).

## 10. Адаптивность

- `< 768px` — телефон: одна колонка, `.sc-body` без grid.
- `768–1023px` — планшет: возможны две колонки.
- `≥ 1024px` — десктоп: двухколоночная раскладка detail-страниц.
- `.sc-body` — `display:grid; grid-template-columns:1fr 1fr` на десктопе, `1fr` на телефоне.

## 11. Именование CSS-классов

- Компоненты: `btn`, `badge`, `card`, `dialog`, `section`, `stat`, `srow`.
- Детальная страница: `sc-head`, `sc-title`, `sc-name`, `sc-meta`, `sc-body`, `sc-left`, `sc-right`, `sc-col`, `sc-dl`, `sc-note`, `sc-actions`.
- Формы: `field`, `field-label`, `field-row`, `api-form`, `api-form-row`, `api-check`.
- Модификаторы: `--primary`, `--secondary`, `--danger`, `--text`, `--back`, `--row`, `--link`.
- Метрики: `stat-grid`, `stat`, `spark-line`, `spark-row`.

## 12. Правила

1. **Один элемент — один паттерн.** Если элемент существует на одной странице,
   на всех других он выглядит и работает так же.
2. **Цвета — только из токенов.** Никаких inline-цветов, никаких `#hex` в JS/CSS.
3. **Кнопка «Назад» — всегда `variant="back"`**, единый текст `'< Назад'`/`'< Back'`.
4. **Ползунок — только через `.slider-row` + `.slider` + `.slider-value`.**
   Никаких `input[type=number]` для значений с ограниченным диапазоном.
5. **Секции — только через `<Section>`.** Никаких `<h3>` без секции.
6. **Действия внизу — только `.sc-actions--row`.** Кнопки равной ширины.
7. **Пустые состояния — только `<EmptyState>` или `<SectionEmpty>`.**
8. **Загрузка — только `.skeleton` или `loading` на кнопке.**
