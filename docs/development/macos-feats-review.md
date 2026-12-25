# Ревизия функциональных возможностей, реализованных только на macOS

Снимок репозитория: коммит `566b811a` (merge PR #347; в рабочем дереве не закоммичен родственный `docs/development/linux-feats-review.md`). Целевые ОС: **Linux** (amd64/arm64), **macOS** (arm64), **Windows** (amd64).

## Назначение и критерии отбора

Документ исчерпывающе перечисляет каждую функциональную возможность c0wrk, которая **реально реализована на macOS**, но на хотя бы одной из остальных целевых ОС **отсутствует, заглушена** (no-op, ветка без эффекта или возврат «всегда granted») **или функционально урезана**. Каждая запись содержит описание, кодовые привязки (файлы / символы / конфигурация) и поведение на каждой из трёх ОС.

Возможности, реализованные **везде, но разными платформенными механизмами** (трей через AppKit/SNI/Shell_NotifyIcon, PTY через openpty/ConPTY, keyring через login keychain/Secret Service/Credential Manager и т.п.), в список **не входят** — они сведены в отдельную таблицу «Исключено по критериям» вместе с обратной асимметрией (возможности Linux/Windows, отсутствующие на macOS).

Разделы № 8–11 — unix-механизмы, реализованные на **macOS и Linux** и заглушенные/урезанные на Windows: они удовлетворяют критерию (реализованы на macOS, заглушены/урезаны на Windows) и включены для самодостаточности документа; параллельно разобраны в `docs/development/linux-feats-review.md` № 9–12 с линуксовой точки зрения.

## Метод инвентаризации (для повторной ревизии)

Повторный проход по тем же критериям должен воспроизвести источники, из которых собран этот список:

1. **Go build-теги**: `rg -l '//go:build' --glob '*.go'` — все платформенные пары файлов (`*_darwin.go`/`*_other.go`, unix-пары `//go:build darwin || linux`, `*_windows.go`-пары), плюс **неявные GOOS-суффиксы без тегов** (суффикс `_darwin` в имени файла сам ограничивает сборку darwin): `core/updater/installer_darwin.go`, `desktop/native_crash_darwin.go`.
2. **Ветвления `runtime.GOOS`** в production-коде (не в `*_test.go`): `rg -n 'runtime\.GOOS' --glob '!*_test.go'` — включая пакетные переменные-платформы `notificationAuthorizationPlatform` / `showWindowPlatform` / `trayPlatform` в `desktop/` (каждая читает `runtime.GOOS`).
3. **Фронтенд-гейты**: `isMacHost()` / `isLinuxHost()` из `frontend/src/lib/platform.ts` — все места использования (`rg -n 'isLinuxHost|isMacHost' frontend/src`).
4. **Платформенные условия сборки/CI**: `Makefile`, `build.ps1`, `wails.json`, `.github/workflows/ci.yml`, `.github/workflows/release.yml` (в `wails.json` и `build.ps1` платформенных условий macOS нет).
5. **Маркеры-строки**: `rg -n -i 'macos[- ]only|only supported on macos|unsupported on|not supported on' --glob '!*_test.go'`.

## Сводная таблица

| # | Возможность | macOS | Linux | Windows |
| --- | --- | --- | --- | --- |
| 1 | Меню приложения (AppKit: About / Hide / Hide Others / Show All / Quit) | полная | отсутствует (меню Wails по умолчанию) | отсутствует (меню Wails по умолчанию) |
| 2 | Dock-тайл при hide-to-tray (activation policy) | полная | заглушка (no-op) | заглушка (no-op) |
| 3 | Power-wake-детект + восстановление WKWebView (suspend/крах web-content process) | полная | отсутствует | отсутствует |
| 4 | Классификация SIGSEGV-краха main-loop (crash-форензика) | работает | заглушка (no-op) | заглушка (no-op) |
| 5 | Запрос/проверка авторизации системных уведомлений | полная | отсутствует (всегда granted) | отсутствует (всегда granted) |
| 6 | Storage-liveness-проба (сетевые/облачные/синхронизируемые тома) | полная | отсутствует (нейтральный no-op) | полная (другие маркеры) |
| 7 | Загрузка shell-окружения при старте | работает | no-op (не требуется) | no-op (не требуется) |
| 8 | Дамп диагностического бандла по SIGUSR1 | работает | работает | заглушка (no-op) |
| 9 | Захват сырого stderr (fd 1/2) в crashlog | полный | полный | урезан (только Go-переменные) |
| 10 | Предполётная проверка свободного места (tool-manager) | работает | работает | no-op-заглушка |
| 11 | Восстановление POSIX-имён из архива сессии | полное | полное | урезано (пропуск записей) |

---

## 1. Меню приложения (AppKit)

**Что это.** Кастомное меню приложения macOS (подменю приложения About / Hide / Hide Others / Show All / Quit + роли Edit/Window), собранное из Go вместо Wails-роли App-меню: «About c0wrk» эмитит фронтенд-событие `app:open_settings` (Settings → About) — нативная роль умеет только хардкоженный NSAlert-попап без колбэка; «Hide Others»/«Show All» выполняются cgo-вызовами AppKit (`NSApp hideOtherApplications:`/`unhideAllApplications:`), для которых нет Wails-runtime API.

**Кодовые привязки.**

- `desktop/appmenu_darwin.go` (`//go:build darwin`) — `ApplicationMenu(a *App) *menu.Menu` (собирает `newApplicationMenu` поверх `appMenuHooks`), cgo-хелперы `c0wrkHideOtherApplications`/`c0wrkUnhideAllApplications`, обёртки `hideOtherApplications`/`unhideAllApplications` (main thread через `trayOnMain`).
- `desktop/appmenu.go` — платформонейтральный каркас: `newApplicationMenu`, `buildAppMenu` (About / разделитель / Hide / Hide Others / Show All / разделитель / Quit), `EventAppOpenSettings = "app:open_settings"`, `requestOpenSettings`, `appMenuQuit`, `hideApplication`, `settingsTabAbout`.
- `desktop/appmenu_other.go` (`//go:build !darwin`) — заглушка: `ApplicationMenu` возвращает `nil` (сигнал Wails построить меню по умолчанию, `options.processMenus`).
- Взведение: `main.go` — `Menu: desktop.ApplicationMenu(app)`.
- Фронтенд: `frontend/src/hooks/useOpenSettings.ts` — потребитель `app:open_settings` (монтируется у корня приложения).
- Спека: `specs/contracts/event-catalog.md` (событие `app:open_settings`).

**Поведение по ОС.**

- **macOS**: «About c0wrk» открывает диалог настроек через событие; «Hide c0wrk» — `wailsRuntime.Hide`; «Hide Others»/«Show All» — NSApp-хелперы; «Quit» повторяет путь нативного Cmd+Q (`appMenuQuit` → `wailsRuntime.Quit` → close guard).
- **Linux / Windows**: `ApplicationMenu` возвращает `nil` — Wails строит своё меню по умолчанию; пунктов Hide Others / Show All нет, событие `app:open_settings` не эмитится никогда (вкладка About доступна только из UI настроек).

## 2. Dock-тайл при hide-to-tray

**Что это.** Убирание dock-тайла (вместе со строкой меню) при сворачивании окна в трей и восстановление при обратном показе — переключение activation policy `NSApplicationActivationPolicyAccessory` ↔ `Regular`. Только на macOS присутствие в Dock привязано к приложению, а не к окну: без этого свёрнутое в трей окно оставляло бы «мёртвую» иконку приложения в Dock.

**Кодовые привязки.**

- `desktop/dock_darwin.go` (`//go:build darwin`) — `dockIconHide`/`dockIconRestore`, cgo `c0wrkDockSetIconHidden` (frameworks Foundation/AppKit), диспетчеризация через `trayOnMain` (main queue).
- `desktop/dock_other.go` (`//go:build !darwin`) — no-op-заглушки: «only macOS ties a task-bar presence to the application activation policy — the Linux/Windows task-bar buttons belong to the window and already vanish with WindowHide».
- Адаптеры и вызовы: `desktop/app.go` — `hideDockIcon`/`restoreDockIcon` (seams `dockIconHideFn`/`dockIconRestoreFn`) и darwin-ветка `showWindow` (`restoreDockIcon()` перед raise); `desktop/exit_guard.go` — hide-to-tray проход.
- Спека: `specs/domains/tray.md` (dock tile).

**Поведение по ОС.**

- **macOS**: при минимизации в трей тайл исчезает (строка меню уходит с ним — вызов строго после скрытия окна), при reveal возвращается; идемпотентно для уже-Regular приложения (каждый startup-reveal).
- **Linux / Windows**: заглушка — кнопка панели задач принадлежит окну и исчезает вместе с `WindowHide`; переключать activation policy не нужно.

## 3. Power-wake-детект и восстановление WKWebView

**Что это.** Двухканальная защита рендеринга на macOS: (а) наблюдатели пробуждения системы/дисплея (`NSWorkspaceDidWakeNotification`/`NSWorkspaceScreensDidWakeNotification`) → отложенный нативный `-[WKWebView reload]` — лечит «пустое окно после сна» (web-content процесс приостановлен: `WindowReloadApp`/evaluateJavaScript бессильны, повторная навигация тем же URL — no-op WebKit); (б) runtime-инжекция селектора `webViewWebContentProcessDidTerminate:` в `WailsContext` (единственный публичный хук WKNavigationDelegate, который Wails не реализует — комментарий кода называет v2.12.0; на актуальном пине v2.16.0 инжекция всё ещё нужна, а статус 2 «селектор уже есть» обработан на случай будущей версии) → дебаунс-перезагрузка + логирование тихой смерти web-content процесса (краш, memory ceiling, OS-kill).

**Кодовые привязки.**

- `desktop/powerstate_darwin.go` (`//go:build darwin`) — `registerPowerWakeObserver` (wake-обсерверы + recovery-логгер + инжекция хука), `reloadWebviewNative() bool` (нативный reload, возвращает `true`), C-часть: `c0wrkInstallRecoveryOnMain`/`c0wrkInstallWebviewRecovery` (`class_addMethod` на `objc_getClass("WailsContext")`, статусы 0/1/2 через `c0wrkRecoveryHookInstalled`), IMP `c0wrkWebContentProcessDidTerminateIMP` (дебаунс 3 c), `c0wrkReloadWebview`, колбэки `c0wrkOnPowerWake`/`c0wrkLogWebviewRecovery`.
- `desktop/powerstate_other.go` (`//go:build !darwin`) — заглушки: `reloadWebviewNative() → false`, `registerPowerWakeObserver` — no-op («NSWorkspace wake detection and the blank-after-sleep bug it mitigates are macOS-only»).
- Взведение: `desktop/startup.go` — Phase 6, `registerPowerWakeObserver(log, …)` (дебаунс 10 c на двойное событие wake, `deferredWakeReload` с `wakeReloadDelay` 1500 мс, отмена по shutdown-контексту); `reloadFrontend` — нативный reload прежде `wailsRuntime.WindowReloadApp`.
- Решение: `specs/decisions/018-macos-webview-recovery.md`.

**Поведение по ОС.**

- **macOS**: оба канала активны — лог «registered macOS power-state wake observer», восстановление после сна и после гибели web-content процесса; инсталляция хука выполняется на main queue (гонка с method cache WailsContext — SIGSEGV-краш 2026-11-18).
- **Linux / Windows**: наблюдателей нет, хук не ставится; `reloadFrontend` ограничен `WindowReloadApp` (JS-путь) — автоматического восстановления подвисшего/погибшего процесса рендера нет.

## 4. Классификация SIGSEGV-краха main-loop

**Что это.** Пост-крэш-форензика: при нечистом выходе предыдущего запуска хвост `stderr.log` (≤ 1 МиБ) сканируется на сигнатуру «SIGSEGV во время cgo-исполнения в Wails RunMainLoop» (краш-класс нативного main-loop macOS) — предупреждение направляет оператора к macOS DiagnosticReports за нативными фреймами.

**Кодовые привязки.**

- `desktop/native_crash_darwin.go` (без build-тега — платформенность только неявным суффиксом `_darwin`) — `reportNativeCrash(log, logDir)`, `previousMainLoopFault` (маркеры: баннер запуска `crashlog.RunBannerPrefix` + pid текущего запуска, отсутствие exit-баннера предыдущего, `\nSIGSEGV: segmentation violation\nPC=`, `\nsignal arrived during cgo execution\n\ngoroutine 1 `, фрейм `darwin._Cfunc_RunMainLoop` в первом сегменте стека), `nativeCrashTailLimit = 1 << 20`.
- `desktop/native_crash_other.go` (`//go:build !darwin`) — no-op-заглушка `reportNativeCrash`.
- Вызов: `desktop/startup.go` — при `a.prevRunCrashed` (после `crashlog.ReportUncleanShutdown`).
- Спека: `specs/domains/crash-logging.md`.

**Поведение по ОС.**

- **macOS**: Warn «previous stderr segment shows SIGSEGV during cgo in Wails RunMainLoop; check macOS DiagnosticReports for native frames».
- **Linux / Windows**: заглушка — классификация отсутствует; общий маркер нечистого выхода (`ReportUncleanShutdown`, питающий crash-loop self-heal трея) работает везде.

## 5. Запрос/проверка авторизации системных уведомлений

**Что это.** macOS — единственная целевая ОС с реальным промптом авторизации уведомлений (UNNotificationCenter): при инициализации моста запрашивается разрешение (отказ — НЕ ошибка: сервис поднят, пользователь включает уведомления в настройках ОС), а непромтящее чтение статуса питает хинт Settings «уведомления отключены в настройках ОС».

**Кодовые привязки.**

- `desktop/notifications.go` — пакетная переменная `notificationAuthorizationPlatform = runtime.GOOS`; darwin-ветка `InitNotifications` → `wailsRuntime.RequestNotificationAuthorization` (denial логируется Info «notification authorization denied; re-enable via OS Settings → Notifications»); `CheckNotificationAuthorization` — непромтящее чтение статуса (seam `notificationsAuthCheckFn`).
- Фронтенд: `frontend/src/api/notifications.ts` (`checkNotificationAuthorization`), `frontend/src/components/settings/SystemNotificationSettings.tsx` — одна проверка на mount, fail-open (хинт только на genuine denial).
- Спека: `specs/domains/frontend/system-notifications.md` (Authorization).

**Поведение по ОС.**

- **macOS**: запрос при первом init; статус читается для Settings-хинта.
- **Linux / Windows**: запрос пропускается («Skipped elsewhere to avoid a needless runtime round-trip»); `CheckNotificationAuthorization` вне macOS у Wails-runtime всегда возвращает granted (true, nil) — промпта нет, хинт недостижим.

## 6. Storage-liveness-проба (сетевые/облачные/синхронизируемые тома)

**Что это.** Advisory-проба класса хранилища рабочей директории проекта и конфиг-директории c0wrk: сетевой том, облачные placeholder-файлы, синхронизируемая конфиг-директория → один Warn + один toast `runtime_error` (`error_code workspace_storage_advisory`; workspace — раз на проект/сессию, конфиг-директория — раз на сессию). Detection-only, поведение не меняет.

**Кодовые привязки.**

- `backend/storageprobe/statfs_darwin.go` (`//go:build darwin`) — `statfsVolume` (отсутствие флага `MNT_LOCAL` 0x00001000 → network), `configDirFindings` + `darwinSyncRoots` (`~/Library/Mobile Documents` — iCloud Drive, `~/Library/CloudStorage` — FileProvider сторонних провайдеров: OneDrive, Dropbox, …), `resolveRealPath` (разрешение симлинков), `pathutil.IsWithinPathFold` (регистронезависимый контейнмент под APFS).
- `backend/storageprobe/statfs_other.go` (`//go:build !darwin && !windows`, т.е. Linux) — нейтральный no-op: `statfsVolume` возвращает пустой класс, `configDirFindings` — nil («Report nothing rather than guess»: надёжного mount-class API без shelling out нет, а shelling out может зависнуть ровно на тех «зависших» томах, которые проба ищет).
- `backend/storageprobe/statfs_windows.go` (`//go:build windows`) — `GetDriveTypeW` (`DRIVE_REMOTE`) + `FILE_ATTRIBUTE_RECALL_ON_DATA_ACCESS` (placeholder-файлы OneDrive Files On-Demand).
- Каркас: `backend/storageprobe/storageprobe.go` — `ProbeWorkspace`/`ProbeConfigDir` за seam `statfsProbe`, виды `KindNetworkVolume`/`KindPlaceholderFiles`/`KindSyncedConfigDir`.
- Wiring: `backend/frontend_api_storageprobe.go` — `probeStorageAdvisories`/`probeWorkspaceLiveness`/`probeConfigDirLiveness`, `storageAdvisoryMessage`, код `workspace_storage_advisory`; вызывается из real-switch пути `SwitchProject` (`backend/frontend_api_project.go`).
- Спека: `specs/domains/workspace.md` («Workspace storage liveness advisory»), `specs/contracts/event-catalog.md`.

**Поведение по ОС.**

- **macOS**: сетевые/нелокальные тома по statfs-флагам; конфиг-директория под iCloud/FileProvider-корнем → advisory.
- **Windows**: сетевой диск по типу диска, облачные placeholder-файлы по атрибуту (синхрорут-контейнмент не нужен — placeholder-флаг закрывает потребность).
- **Linux**: проба всегда молчит — advisory-канал не срабатывает никогда; единственная целевая ОС без детекта.

## 7. Загрузка shell-окружения при старте

**Что это.** `LoadShellEnvironment`: до любого другого init переменные окружения добираются из login-shell пользователя (`<shell> -l -c printenv`, таймаут 5 c) — Finder/Dock-запуски не наследуют shell-env. PATH всегда берётся из профиля (наследуемый от Finder PATH минимален — `/usr/bin:/bin:/usr/sbin:/sbin`), остальные переменные не перезаписывают уже заданные лаунчером значения.

**Кодовые привязки.**

- `backend/config/shell_env.go` — `LoadShellEnvironment` (ранний возврат при `runtime.GOOS != "darwin"`), выбор шелла через `internal/shellresolver` (`shellresolver.Resolve`).
- Вызов: `desktop/startup.go` — Phase 1, до резолва конфига; инвариант «до любого другого init» зафиксирован в `SECURITY.md` и `AGENTS.md`.
- Спеки: `specs/domains/configuration.md`, `specs/domains/llm-providers.md`; нюанс nvm/PATH (login-shell, не `.zshrc`) — `specs/domains/tool-system/mcp-gateway.md`.

**Поведение по ОС.**

- **macOS**: env из login-shell; `${VAR}`-разы в `config.yaml` и PATH-резолвы (rg, uv, stdio-MCP-команды) работают при Finder-запуске.
- **Linux / Windows**: no-op — запуски наследуют окружение родительского процесса (терминал/CI); потребность не возникает.

## 8. Дамп диагностического бандла по SIGUSR1

**Что это.** Обработчик SIGUSR1, пишущий тот же диагностический бандл, что и RPC `DumpDiagnostics` (стеки горутин, факты сборки/процесса, сессии, проекты, состояние MCP, каталоги скиллов/агентов, реестр векторного индекса), — терминальный канал диагностики зависшего окна. Unix-механизм (darwin+linux); на Windows — no-op. Подробный разбор — `linux-feats-review.md` № 9.

**Кодовые привязки.**

- `desktop/diagnostics_signal_unix.go` (`//go:build darwin || linux`) — `installDiagnosticsSignalHandler`, `diagnosticsSignal = syscall.SIGUSR1`.
- `desktop/diagnostics_signal_other.go` (`//go:build !darwin && !linux`) — no-op-заглушка.
- Взведение: `desktop/startup.go` (`installDiagnosticsSignalHandler`, до Phase 2).
- Фронтенд: `frontend/src/components/settings/diagnosticsHint.ts` — подсказка с рецептом `kill -USR1 <pid>` показывается на локальных mac/Linux-хостах (`isMacHost() || isLinuxHost()`).
- Спека: `specs/domains/diagnostics.md`.

**Поведение по ОС.**

- **macOS**: сигнал пишет бандл (триггер `DiagnosticsTriggerSignal`), логирует путь/размер; Shutdown освобождает обработчик.
- **Linux**: то же (сигнал есть на linux).
- **Windows**: SIGUSR1 не существует — заглушка no-op; бандл доступен только через RPC.

## 9. Захват сырого stderr (fd 1/2) в crashlog

**Что это.** Crash-логирование (`~/.c0wrk/logs/stderr.log`): на Unix дескриптор файла дампа **dup2-ится на fd 1 и fd 2**, поэтому сырые write(2)-выводы — Go-runtime panic/fatal-дампы и вывод нативных библиотек (WKWebView/WebKit, ONNX) — попадают в `stderr.log`. Unix-механизм (darwin+linux); на Windows — урезан. Подробный разбор — `linux-feats-review.md` № 10.

**Кодовые привязки.**

- `backend/crashlog/redirect_unix.go` (`//go:build darwin || linux`) — `redirectStdio` (dup2 на fd 1/2), `reraise` (восстановление disposition и повторная доставка сигнала).
- `backend/crashlog/redirect_windows.go` (`//go:build windows`) — `redirectStdio` переназначает только Go-переменные `os.Stdout`/`os.Stderr`; `reraise` — `os.Exit(1)`.
- Общее: `backend/crashlog/crashlog.go` (`Install`, `Capture`, ротация, баннеры).
- Спека: `specs/domains/crash-logging.md`.

**Поведение по ОС.**

- **macOS**: полный захват — runtime-дампы паник/фатальных ошибок, нативный вывод, сигнальные линии; истинная причина смерти по сигналу сохраняется через re-raise.
- **Linux**: то же самое (тот же `redirect_unix.go`).
- **Windows**: **функционально урезано** — переназначаются только Go-уровневые переменные; сырые panic-дампы и вывод нативных библиотек в `stderr.log` не попадают; re-raise невозможен — `os.Exit(1)`.

## 10. Предполётная проверка свободного места (tool-manager)

**Что это.** Перед загрузкой/установкой управляемого инструмента (`rg`, `uv`, `markitdown`) — проверка достаточности свободного места на томе, чтобы падать с понятной ошибкой до долгой загрузки. Unix-механизм (darwin+linux); на Windows — no-op. Подробный разбор — `linux-feats-review.md` № 11.

**Кодовые привязки.**

- `core/toolmanager/manager_diskcheck_unix.go` (`//go:build !windows`) — `checkDiskSpace` через `syscall.Statfs` (`Bavail × Bsize`, best-effort).
- `core/toolmanager/manager_diskcheck_windows.go` (`//go:build windows`) — no-op-заглушка.
- Спека: `specs/domains/tool-manager.md` / `specs/decisions/010-tool-manager.md`.

**Поведение по ОС.**

- **macOS** (и Linux): проверка выполняется; при нехватке — явная ошибка «only N MB free (need at least M MB)» до скачивания.
- **Windows**: no-op — нехватка места проявляется позже ошибкой записи/скачивания.

## 11. Восстановление POSIX-имён из архива сессии

**Что это.** Импорт архива сессии (`RestoreFiles`): записи с именами, легальными на POSIX (например `report_10:30.md`), на POSIX-ОС восстанавливаются полностью. Unix-семантика (darwin+linux); на Windows — урезано. Подробный разбор — `linux-feats-review.md` № 12.

**Кодовые привязки.**

- `backend/sessionexport/archive.go` — `entryNamePlatformLegal`, `platformForbiddenNameChars` (`\:` только на Windows), `windowsNameRules`, `windowsReservedDeviceNames` (con/prn/aux/nul/com1-9/lpt1-9), warn-and-skip класс в `RestoreFiles` («entry … skipped: file name not supported on this platform»).

**Поведение по ОС.**

- **macOS** (и Linux): любая POSIX-легальная запись архива восстанавливается как есть.
- **Windows**: **функционально урезано** — записи, чьи имена содержат `:`/`\` или совпадают (без учёта регистра/расширения) с зарезервированными DOS device-именами, пропускаются с предупреждением.

---

## Исключено по критериям (реализовано везде разными механизмами)

Повторная ревизия не должна заносить эти пункты в список: возможность есть на **всех трёх** ОС, различается только механизм.

| Возможность | Механизм по ОС | Привязки |
| --- | --- | --- |
| Системный трей (иконка, меню, minimize-to-tray) | macOS: нативный AppKit-контроллер (retained `NSStatusItem`, main-queue диспетчеризация); Linux: SNI/D-Bus (`systray` + пробы `trayHostProbe`/`trayMountProbe`); Windows: Shell_NotifyIcon | `desktop/tray.go`, `desktop/tray_darwin.go`, `desktop/tray_other.go` |
| Тёмная/светлая иконка трея | macOS: KVO `button.effectiveAppearance` (`trayAppearanceDark`); Linux: watcher xdg-desktop-portal color-scheme; Windows: `SetIcon`+`SetDarkModeIcon` | `desktop/tray_theme.go`, `desktop/tray.go` (`pushIconsLocked`) |
| Подъём/фокус окна (трей, клик по баннеру) | macOS: dock-tile restore + raise (`makeKeyAndOrderFront`); Linux: X11 EWMH pager-активация с fallback gtk_window_present; Windows: Show + guarded Restore | `desktop/app.go` (`showWindow`), `desktop/window_activation_linux.go` / `desktop/window_activation_notlinux.go` |
| Транспорт системных уведомлений (баннер + клик) | Linux: собственный D-Bus-транспорт org.freedesktop.Notifications с fail-soft fallback на Wails; macOS/Windows: штатный Wails-runtime | `desktop/notifications_linux.go` / `notifications_notlinux.go`, `desktop/notifications.go` |
| Терминал (PTY) | macOS/Linux: openpty; Windows: ConPTY | `core/terminal/manager.go` / `manager_windows.go` |
| Shell-инструмент агента | macOS/Linux: `bash_exec`; Windows: `posh_exec` (+ flowsh-анализ для обоих) | `core/tools/shelltool_unix.go` / `shelltool_windows.go`, `core/prompts/shell_tool_unix.go` / `shell_tool_windows.go` |
| OS-keyring для секретов провайдеров | macOS: login keychain; Linux: Secret Service; Windows: Credential Manager (различается только текст подсказки при ошибке) | `backend/providerauth/store.go` (`keyringHint`) |
| Буфер обмена (текст/изображение/файлы) | macOS: osascript/JXA NSPasteboard (public.png/tiff, file-url, text); Linux: wl-paste/xclip; Windows: собственная реализация | `backend/session/clipboard_{darwin,linux,windows}.go` |
| Показ в файловом менеджере (reveal) | macOS: `open -R`; Windows: `explorer /select,`; Linux: `xdg-open` (на Linux без выделения — урезание Linux-стороны, не наоборот) | `backend/frontend_api_workspace_fsops.go` (`DefaultRevealOpener`) |
| Физическая память для AUTO-лимита векторного индекса | macOS: sysctl `hw.memsize`; Linux: `/proc/meminfo`; Windows: gopsutil | `core/memlimit/memlimit_ram_*.go` |
| Single-instance lock + релей второго запуска | Unix: `flock`; Windows: `LockFileEx`; релей — Wails `SingleInstanceLock` (`handleSecondInstanceLaunch`; на macOS — LaunchServices-запуск) | `core/instancelock/lock_unix.go` / `lock_windows.go`, `desktop/singleinstance.go` |
| Ретраи транзитных отказов спавна/удаления бинарников tool-manager | Unix: ETXTBSY; Windows: ERROR_ACCESS_DENIED/SHARING_VIOLATION/LOCK_VIOLATION (антивирус) | `core/toolmanager/probe_transient_other.go` / `probe_transient_windows.go`, `remove_transient_other.go` / `remove_transient_windows.go` |
| Распознавание EADDRINUSE (bind) | Unix: errno EADDRINUSE; Windows: Winsock 10048 | `backend/providerauth/isaddrinuse_unix.go` / `isaddrinuse_windows.go` |
| Lock-gate лексического индекса | Unix: `flock`; Windows: `LockFileEx` | `core/vectorindex/lexical/lockgate_*.go` |
| Liveness-проба pid (crashlog) | Unix: `kill(0)`; Windows: `OpenProcess` | `backend/crashlog/process_unix.go` / `process_windows.go` |
| Запуск staged-updater’а | macOS: LaunchServices `open -n` + поллинг liveness (`pgrep`); Linux: Setsid-детач; Windows: обычный detached-стартап + reap | `backend/updater_detach_{darwin,linux,windows}.go` |
| Установка обновления (стейджинг/релонч/подпись) | macOS: swap `.app`-бандла + LSUIElement-обёртка апдейтера + ad-hoc codesign; Linux: swap дерева установки; Windows: свой инсталлер | `core/updater/installer_{darwin,linux,windows}.go`, `installer_launchpath_other.go` |
| Имя ONNX-библиотеки / PATH-разделитель / разделители путей / env терминала | `.dylib`/`.so`/`.dll`; `:`/`;`; `/`/`\` | `backend/modelpaths.go`, `core/builder_mcp.go` (`stdioPATHKey`), `frontend/src/lib/mcpPathExtensions.ts`, `frontend/src/lib/fileTreeNames.ts` |
| Открытие URL в системном браузере (OAuth) | macOS: `open`; Windows: `rundll32 url.dll,FileProtocolHandler`; Linux: `xdg-open` | `backend/providerauth/oauth.go` (`DefaultBrowserOpener`, `hostOS`) |
| Неявные временные корни допустимых путей сессии | Unix: `/tmp` + os.TempDir(); Windows: os.TempDir() + `%SystemRoot%\Temp` | `backend/session/manager_execution.go` (`implicitTempRoots`) |
| Именование бинарников/обёрток/ассетов инструмента и апдейта | Unix: `c0wrk-updater`, shell-обёртка `#!/bin/sh`; Windows: `.exe`/`.cmd`; архив-нейминг `<goos>-<goarch>` | `core/toolmanager/install.go`, `manager.go` (`binaryPath`), `platform.go`, `python_pin.go`, `core/updater/installer.go` (`stagingUpdaterName`), `core/updater/assets.go` (`CurrentPlatform`) |
| Семантика exec-bit для git-хуков | Unix: проверка `Perm&0111`; Windows: любой существующий файл хука исполняем | `core/workspace/gitcommitsuppress.go` (`hookIsExecutable`) |
| Кейс-инсенсивность путей (кэш сессии) | macOS/Windows: детект регистронезависимой ФС; Linux: ФС регистрозависима — детект честно возвращает false (один и тот же код) | `backend/session/manager_execution.go` (`detectCaseInsensitive`), `backend/session/manager.go` (`detectCaseInsensitiveFn` → fl1nt `pathutil.DetectCaseInsensitive`) |
| Cmd/Ctrl-модификаторы хоткеев, CodeMirror-кеймапы | macOS: Cmd (зум — Cmd/Ctrl+колесо); Windows/Linux: Ctrl (плюс свои редо-биндинги) | `frontend/src/hooks/useCtrlWheelScale.ts`, `useTabHotkeys.ts`, `frontend/src/lib/cmChatKeymap.ts` |

## Исключено по критериям (обратная асимметрия — реализовано НЕ на macOS)

Возможности, которых на macOS нет, а на других ОС есть (в список не входят по определению критериев; подробный разбор — `linux-feats-review.md` № 1–8):

- Политика аппаратного ускорения webview (GPU policy) — Linux-only — `desktop/webview_gpu_policy.go` (`webviewGpuPolicyOptions` возвращает `nil` при `goos != "linux"`), `backend/webview_gpu.go`, `backend/frontend_api_webview.go`, `frontend/src/components/settings/WebviewGpuPolicySettings.tsx`.
- DMABUF-watchdog «серого окна» + авто-fallback + relaunch — Linux-only — `backend/webview_gpu_watchdog.go` (watchdog не создаётся вне Linux), `backend/webview_gpu_watchdog_relaunch_{linux,other}.go`.
- Post-mortem fallback по Wayland EPROTO-крашу — Linux-only — `backend/webview_gpu_postmortem.go`.
- NVIDIA-обход явной синхронизации (`__NV_DISABLE_EXPLICIT_SYNC`) — Linux-only — `core/webviewgpu/nvidia.go`.
- Аппаратное ускорение векторного индекса (CUDA/OpenVINO-флейворы, linux/amd64) — Linux-only — `core/updater/flavor.go` (`FlavorCPU` вне linux/amd64), `Makefile` (`fetch-onnx-gpu`/`fetch-onnx-openvino`), `frontend/src/components/settings/VectorIndexSettings.tsx`.
- Перечисление установленных шрифтов (`ListFontFamilies`, fontconfig/fc-list) — Linux-only, на macOS/Windows заглушка-ошибка — `backend/fontlist_{linux,other}.go`.
- Детект системных шрифтов рабочего стола (`GetSystemFonts`, GNOME/gsettings) — Linux-only, на macOS/Windows заглушка-ошибка — `backend/systemfont_{linux,other}.go`.
- Управление временем жизни баннера уведомлений (freedesktop `expire_timeout`) — Linux-only — `desktop/notifications.go` (`notificationExpireTimeoutMs`), `desktop/notifications_linux.go`, `backend/config/config.go` (`notifications.banner_timeout_seconds`).
- Скрытие консоли дочерних процессов — Windows-only — `internal/sysproc/sysproc_windows.go`.

## Кросс-платформенные «macOS-only» упоминания, не являющиеся возможностями

- `Mac: &mac.Options{}` в `main.go` — ненулевой пустой блок восстанавливает zoomable-поведение окна macOS (зелёная кнопка fullscreen; wails#5519: при `nil` WailsContext явно гасит NSWindowZoomButton). Это включение дефолтного поведения окна, а не отдельная возможность — максимизация/фуллскрин доступны на всех трёх ОС нативно.
- `scripts/wails-darwin.py` + `Makefile` `WAILS_WRAPPER` (только Darwin) — build-time патч Wails `Application.m` (балансировка release NSString в ExecJS, wails#6214; проверка хэша файла и версии модуля Wails v2.16.0) — механизм сборки, не пользовательская возможность. См. `specs/domains/tray.md`.
- `Makefile`, прочие Darwin-условия — механика сборки/дистрибуции: мак-вариант иконки `build/appicon-macos.png` (`WAILS_APPICON_STAGE`, непрозрачный фон `#1d2025`, восстановление через trap); пиннинг ONNX-архива `onnxruntime-osx-arm64` (Intel-mac — fail-closed: архива не существует, дайджест пиннить нечему); `APP_BUNDLE_DIR`/`APP_MODELS_DIR` — layout `.app`-бандла; bash-рецепты `fetch-onnx`/`fetch-embedding-model` на Darwin/Linux против `scripts/*.ps1` на Windows; `SHASUM` (`shasum` на macOS против `sha256sum`); запрет переписывания установленной ONNX-dylib (инвалидация подписи Mach-O → SIGKILL на dlopen).
- `.github/workflows/release.yml` job `build-macos` (`make build`, упаковка `ditto -c -k --keepParent` — сохранение структуры `.app` (симлинки/права/xattr), артефакт `c0wrk-desktop-macos-arm64.zip`) и `.github/workflows/ci.yml` job `macos` (macos-15, brew ripgrep, lint) — CI/дистрибуция, не runtime-возможности.
- Тестовые файлы `*_darwin_test.go` / `powerstate_darwin_hook_test.go` / `tray_other_compile_test.go` — покрывают платформенные ветки; сами возможности перечислены в разделах выше или реализованы везде.
- Поля GOOS/GOARCH в телеметрии (`backend/providerauth/device_headers.go`, `backend/frontend_api_diagnostics.go`) и GOOS в `buildNotificationID` (`desktop/notifications.go`) — передача фактов, не ветвление поведения.
- Атомный no-replace rename: платформенные сисвызовы (`renamex_np` — macOS-only, `renameat2` — Linux-only) **не используются ни на одной ОС** — везде advisory Lstat-проверка перед `os.Rename` (`backend/frontend_api_workspace_fsops.go` `RenameEntry`); асимметрии нет.
- **Граница обзора — SDK fl1nt** (`/Users/vkochetkov/Repositories/fl1nt`, подключён через go.work; в `go.mod` c0wrk пинится опубликованная версия): ревизия охватывает репозиторий c0wrk. Платформенные пары fl1nt — механизмы/эквивалентные фолбэки, не macOS-возможности c0wrk: `bash_exec`/`posh_exec` (`tools/builtins/bash.go`/`posh.go`), effective-access X_OK при dial-time резолве stdio-команд MCP (`tools/mcp/stdio_access_unix.go`/`_other.go`), advisory-lock appendcodec (`appendcodec/lock_*.go`), errno-маппинги (`llm/errno_*.go`, `pathutil/errnametoolong_*.go`), O_NOFOLLOW-эквиваленты (`safeio/open_*.go`), symlink-invalidpath (`tools/symlink_invalidpath_*.go`), Windows job objects (`sysproc/job_windows.go`), фильтр stdio-env и PATH-мерджинг по ОС (`tools/mcp/server.go`, `stdio_path.go`), null-device и case-fold ключей реестра (`tools/harmless_paths.go`, `appendcodec/writer.go`).

---

## Кандидаты на перенос на другие ОС

Раздел построен на основе сводной таблицы: для каждой macOS-возможности оценено, имеет ли смысл её реализация на остальных целевых ОС. Критерий включения: на целевой ОС существует **технически реализуемый механизм** и перенос закрывает реальную потребность (деградация UX, потеря данных, недоступная диагностика). Обозначения в ячейках: **да — …** (перенос целесообразен, указан возможный механизм), **ограниченно/частично — …** (перенос возможен не в полном объёме), **уже есть** (unix-механизм уже покрывает и Linux — см. сводную таблицу), **—** (перенос нецелесообразен, причина указана в ячейке или после таблицы). № — номер пункта ревизии; пропущенные номера 2, 3, 5, 7 объяснены после таблицы.

| № | Возможность | Linux | Windows | Ценность переноса |
| --- | --- | --- | --- | --- |
| 1 | Меню приложения | ограниченно — платформонейтральный каркас `newApplicationMenu` собирается и там (Wails принимает `options.Menu` на всех ОС — не-macOS сейчас получает дефолт `options.processMenus`); но конвенция меню-бара как элемента ОС на Linux не свойственна приложениям c0wrk-класса, а Hide Others / Show All — AppKit-модель приложений | ограниченно — тот же механизм `options.Menu`; меню Windows-приложений живёт в окне приложения | средняя: «About c0wrk» как аффорданс системного меню (сейчас вкладка About доступна только через Settings) |
| 4 | Классификация SIGSEGV main-loop | ограниченно — потребовала бы собственной сигнатуры (фрейм `darwin._Cfunc_RunMainLoop` на Linux не встречается) | — — сырой stderr не захватывается (см. № 9), классифицировать нечего | низкая: диагностический бонус поверх `ReportUncleanShutdown`, работающего везде |
| 6 | Storage-liveness-проба | да — `statfs` f_type (магики NFS/CIFS) или `/proc/self/mountinfo`; синхроруты — контейнмент путей по аналогу `darwinSyncRoots` | уже есть (`GetDriveTypeW` + placeholder-атрибут) | средняя: каркас (kinds, advisory-канал, once-per-session) уже кроссплатформенный; Linux — единственная ОС, где проба всегда молчит |
| 8 | Дамп по SIGUSR1 | уже есть | да — CLI-флаг / именованный event / pipe вместо сигнала | средняя: терминальный канал диагностики зависшего окна (см. linux-feats-review.md № 9) |
| 9 | Сырой stderr в crashlog | уже есть | частично — `SetStdHandle`/`AttachConsole` (C-level stderr у GUI-процесса Windows нет) | средняя: доказательная ценность crashlog (см. linux-feats-review.md № 10) |
| 10 | Предполётная проверка места | уже есть | да — `GetDiskFreeSpaceExW` (`golang.org/x/sys/windows`) | высокая при тривиальных затратах: явная ранняя ошибка вместо позднего сбоя скачивания |
| 11 | POSIX-имена архива | уже есть | да — санитизация имени (`:`/`\`, префикс для DOS-reserved имён) + отчёт переименований вместо warn-and-skip | высокая: устраняет потерю записей при переносе архива между ОС |

Приоритизация при планировании: № 10, 11 — дёшево и закрывает потерю данных (совпадает с приоритетами linux-ревизии); № 6 — закрытие единственной «слепой» ОС в уже готовом advisory-канале; № 8, 9 — диагностика; № 1, 4 — опционально.

### Перенос нецелесообразен

- **№ 2 (dock-тайл)** — только macOS связывает присутствие в панели задач/Dock с activation policy приложения; на Linux/Windows кнопка принадлежит окну и исчезает вместе с `WindowHide` — эквивалентное поведение уже достигается без переноса.
- **№ 3 (power-wake + восстановление WKWebView)** — классы отказов привязаны к WKWebView: приостановка web-content процесса после сна (macOS 26, blank-after-sleep) и тихая смерть процесса без терминационного хука в Wails. WebKitGTK не воспроизводит suspend-семантику, а процессы WebView2 (Chromium) самолечатся рестартом — детектировать и восстанавливать нечего.
- **№ 5 (авторизация уведомлений)** — концепция промпта существует только в UNNotificationCenter: freedesktop D-Bus `Notify` не гейтит отправителя, Windows-транспорт Wails (go-toast) запроса не имеет — «запрашивать» нечего, а хинт «отключено в ОС» не имеет источника.
- **№ 7 (загрузка shell-окружения)** — потребность порождается запуском из Finder/Dock, не наследующим shell-env; терминальные запуски на Linux/Windows наследуют окружение родителя — перенос был бы no-op по определению.
