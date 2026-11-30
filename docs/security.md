# Безопасность AKES (v0.1.0)

## Уровни доступа

| Уровень | Назначение | Контроль |
|---|---|---|
| `READ` | Чтение файлов, `git status/log/diff`, поиск по памяти и GitHub | Разрешён в рамках настроенных проектов |
| `PREPARE` | Черновики задач, регистрация проектов, `memory.propose`, sync/clone | Разрешён согласно политике проекта |
| `EXECUTE` | Запуск CLI-агентов в изолированной рабочей области | Требует `approval`, привязанного к `task_id` и `spec_hash` |
| `PUBLISH` | Коммит, push ветки, создание PR или GitHub-репозитория | Требует отдельного `PUBLISH` подтверждения |
| `DESTRUCTIVE` | Merge, удаление данных, deployment | Требует явного подтверждения пользователя (автоматически не выполняется) |

## Привязка согласований (`approvals`)

Каждое разрешение фиксируется в таблице `approvals` с полями `task_id`, `spec_hash`, `project_id`, `action_type`, `allowed_scope_json`, `granted_by`, `created_at`. Изменение описания, требований, ограничений или области допустимых изменений пересчитывает `spec_hash`, отзывает старые согласования и возвращает задачу в `draft`.

## Изоляция CLI-агентов (Fail-Closed)

Перед запуском subprocess `execution.Runner`:
1. Создаёт отдельный Git worktree (`data/workspaces/<task_id>`), не изменяя основную копию репозитория.
2. Формирует минимальное окружение из `execution.allowed_env_vars` без API-ключей и секретов AKES.
3. Оборачивает команду в `bwrap` (Linux), `sandbox-exec` (macOS) или `docker`.
4. Если надёжный sandbox не найден, запуск **блокируется** (`ErrSandboxUnavailable`), пока в конфигурации И в конкретной задаче явно не разрешён неизолированный режим.

## Секреты, Auth и Prompt Injection

- Входные тексты из репозиториев, вложений, GitHub и вывода агентов помечены как недоверенные данные и не могут авторизовать инструменты.
- `security.Redactor` маскирует ключи и токены в логах, результатах инструментов, diff и UI.
- `security.IsSensitivePath` и `os.OpenRoot` блокируют доступ инструментов `fs.*` к `.env`, приватным ключам, `.git` и обход через symlinks (включая несуществующие целевые пути).
- `git.Client` принудительно передаёт `-c core.hooksPath=/dev/null -c core.fsmonitor=false`, а `execution.Runner` проверяет целостность файла `.git` в worktree перед проверкой diff и публикацией.
- Аутентификация: PBKDF2-SHA256 (минимум 15 символов, постоянное время проверки), `HttpOnly`/`SameSite=Lax` cookie, CSRF-токены, проверка `Origin` и rate limiting по IP и имени пользователя. Ввод пароля в `akes set-password` разрешён только через TTY без echo или `--stdin` (передача в `argv` отклоняется).
- **Lightweight Multi-User и RBAC:** две роли (`admin` и `user`), изоляция всех данных и FTS5 по `user_id`, запрет доступа `admin` к чужим диалогам/памяти/проектам/ключам/логам, отсутствие impersonation, невозможность блокировки последнего активного `admin`, изоляция `cli_home/<user_id>` в OS sandbox (`bwrap` / `sandbox-exec`).
- **Хранилище секретов (`internal/security/vault.go`) и SSRF (`internal/security/ssrf.go`):** пользовательские API-ключи шифруются AES-256-GCM с мастер-ключом, хранящимся отдельно от SQLite и обычных бэкапов; исходящие запросы проверяются на DNS rebinding, блокировку metadata-адресов и удаление `Authorization` при cross-origin редиректах.
- **Ограничение модели угроз:** администратор хоста/ОС технически имеет доступ к файловой системе и процессу; криптографическая изоляция от владельца хоста не обещается.
# Host terminal access

`execution.terminal_access_mode` controls the `terminal_exec` host diagnostic tool. It defaults to `read-only`; `disabled` rejects all commands, and `full-access` accepts arbitrary argv under the AKES process identity. Set the mode in the runtime YAML configuration. Read-only accepts only exact allowlisted command/argument combinations (disk, filesystem, memory, CPU/process and OS diagnostics); shell syntax and command composition are rejected. Commands run in `<workspaces_dir>/terminal`, with a scrubbed environment containing only PATH and the C locale. Process output and metadata are streamed through the conversation SSE events and bounded by the tool output limit. `terminal_stop` can stop an active process by its process ID.

External CLI status checks use the existing `agent.status` tool and actual adapter probes. Running arbitrary CLI agents is not exposed by this terminal tool.
