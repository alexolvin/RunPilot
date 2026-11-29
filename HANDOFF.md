# HANDOFF

## Правила git

- `git push --force` и `git push --force-with-lease` запрещены для `main`
  и для опубликованных тегов.
- Тег переносится только если `git ls-remote --tags origin` показывает,
  что он не опубликован (отсутствует на remote).
