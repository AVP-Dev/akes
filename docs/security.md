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
- Аутентификация: PBKDF2-SHA256, `HttpOnly`/`SameSite=Lax` cookie, CSRF-токены, проверка `Origin` и rate limiting по IP. Ввод пароля в `akes set-password` разрешён только через TTY без echo или `--stdin` (передача в `argv` отклоняется).
