# Внешние CLI-агенты (`internal/agents/`)

AKES управляет внешними CLI-агентами через типизированные адаптеры без shell-конкатенации (`exec.CommandContext`).

## Поддерживаемые адаптеры (проверено по установленным версиям CLI)

| Адаптер | Проверенная команда запуска | Примечание |
|---|---|---|
| `codex` | `codex exec -C <ws> -s workspace-write --json --ephemeral --skip-git-repo-check -o <file> -` | Промпт передаётся через stdin (`-`) |
| `opencode` | `opencode run --format json --auto --standalone <prompt>` | Рабочий каталог — worktree |
| `pi` | `pi -p --mode json --no-session <prompt>` | Не сохраняет лишних сессий |
| `omp` | `omp -p --mode json --no-session --cwd <ws> <prompt>` | Поддерживает `--cwd` |
| `agy` | `agy -p --output-format stream-json --mode accept-edits <prompt>` | Поддерживает `stream-json` |
| `generic` | Настраиваемый шаблон (`{{workspace}}`, `{{model}}`, `{{prompt}}`) | Для прочих совместимых CLI |

## Жизненный цикл запуска

1. Сервер проверяет актуальное `approval` с совпадением `spec_hash`.
2. Создаётся отдельный Git worktree от зафиксированного `base_commit_sha`.
3. Процесс запускается внутри OS/контейнерного sandbox (`bwrap` / `sandbox-exec` / `docker`) с очищенным окружением.
4. После завершения проверяются: реальный `exit code`, `git diff`, список изменённых файлов и границы `allowed_scope`.
