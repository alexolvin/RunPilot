# QWEN

## Правила git

- `git push --force` и `git push --force-with-lease` запрещены для `main`
  и для опубликованных тегов.
- Тег переносится только если `git ls-remote --tags origin` показывает,
  что он не опубликован (отсутствует на remote).

## Правило 3: тестовые сессии

Тестовые сессии (имена `acc-*`, `test-*`, `diag-*`, `hold-*`, `a4-*` и любые,
созданные тестами/стендом, `test=true`) спавнятся только в разрешённых
тестовых каталогах (`node.tests.allowed_dirs` по узлам), иначе `DIR_FORBIDDEN`.
Тестовые сессии используют только `-L rp-test` (`node.tests.socket`),
никогда не `default`.
