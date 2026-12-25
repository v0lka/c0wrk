# Ревизия функциональных возможностей, реализованных только на Linux

Снимок репозитория: коммит `566b811a` (merge PR #347). Целевые ОС: **Linux** (amd64/arm64), **macOS** (arm64), **Windows** (amd64).

## Назначение и критерии отбора

Документ исчерпывающе перечисляет каждую функциональную возможность c0wrk, которая **реально реализована на Linux**, но на хотя бы одной из остальных целевых ОС **отсутствует, заглушена** (возврат ошибки вида «Linux-only» или no-op) **или функционально урезана**. Каждая запись содержит описание, кодовые привязки (файлы / символы / конфигурация) и поведение на каждой из трёх ОС.

Возможности, реализованные **везде, но разными платформенными механизмами** (трей через AppKit/Shell_NotifyIcon/SNI, PTY через openpty/ConPTY, keyring через Secret Service/Credential Manager/login keychain и т.п.), в список **не входят** — они сведены в отдельную таблицу «Исключено по критериям» вместе с обратной асимметрией (возможности macOS/Windows, отсутствующие на Linux).

## Метод инвентаризации (для повторной ревизии)

Повторный проход по тем же критериям должен воспроизвести источники, из которых собран этот список:

1. **Go build-теги**: `rg -l '//go:build' --glob '*.go'` — все платформенные пары файлов (`*_linux.go`/`*_other.go`, `*_unix.go`/`*_windows.go`, `*_darwin.go`/`*_other.go`).
2. **Ветвления `runtime.GOOS`** в production-коде (не в `*_test.go`): `rg -n 'runtime\.GOOS' --glob '!*_test.go'`.
3. **Фронтенд-гейты**: `isLinuxHost()` / `isMacHost()` из `frontend/src/lib/platform.ts` — все места использования (`rg -n 'isLinuxHost|isMacHost' frontend/src`).
4. **Платформенные условия сборки/CI**: `Makefile`, `build.ps1`, `wails.json`, `.github/workflows/ci.yml`, `.github/workflows/release.yml` (в `wails.json` платформенных условий нет).
5. **Маркеры-строки**: `rg -n -i 'linux[- ]only|only supported on linux|unsupported on|not supported on' --glob '!*_test.go'`.

## Сводная таблица

| # | Возможность | Linux | macOS | Windows |
| --- | --- | --- | --- | --- |
| 1 | Политика аппаратного ускорения webview (GPU policy) | полная | отсутствует | отсутствует |
| 2 | DMABUF-watchdog серого окна + авто-fallback + relaunch | полная | отсутствует (никогда не взводится) | отсутствует (никогда не взводится) |
| 3 | Post-mortem fallback по Wayland EPROTO-крашу | полная | отсутствует | отсутствует |
| 4 | NVIDIA-обход явной синхронизации (Wayland EGL) | применяется | no-op | no-op |
| 5 | Аппаратное ускорение векторного индекса (CUDA/OpenVINO-флейворы) | полная (linux/amd64) | отсутствует (только CPU) | отсутствует (только CPU) |
| 6 | Перечисление установленных шрифтов (`ListFontFamilies`) | полная | заглушка (ошибка) | заглушка (ошибка) |
| 7 | Детект системных шрифтов (`GetSystemFonts`) | полная | заглушка (ошибка) | заглушка (ошибка) |
| 8 | Управление временем жизни баннера уведомлений | полная | отсутствует (параметра нет) | отсутствует (параметра нет) |
| 9 | Дамп диагностики по SIGUSR1 | работает | работает | заглушка (no-op) |
| 10 | Захват сырого stderr (fd 1/2) в crashlog | полный | полный | урезан (только Go-переменные) |
| 11 | Предполётная проверка свободного места (tool-manager) | работает | работает | no-op-заглушка |
| 12 | Восстановление POSIX-имён из архива сессии | полное | полное | урезано (пропуск записей) |

---

## 1. Политика аппаратного ускорения webview (GPU policy)

**Что это.** Явное управление аппаратным ускорением WebKitGTK-webview: настройка `auto / always / on-demand / never`, env-переопределение с наивысшим приоритетом, персистентное состояние в `~/.c0wrk/webview_state.json` и передача эффективной политики в Wails через `linux.Options.WebviewGpuPolicy`.

**Кодовые привязки.**

- `desktop/webview_gpu_policy.go` — `WebviewGpuPolicyOptions` / `webviewGpuPolicyOptions` (возвращает `nil` при `goos != "linux"`), `wailsWebviewGpuPolicy` (компенсация несовпадения порядка Go-enum и C-слоя Wails v2.16.0).
- `backend/webview_gpu.go` — `WebviewGpuPolicyEnvVar = "C0WRK_WEBVIEW_GPU_POLICY"`, `DeriveWebviewGpuRun`, `LoadWebviewGpuState`/`UpdateWebviewGpuState` (`webview_state.json`), канонические значения `WebviewGpuPolicy{Always,OnDemand,Never,Auto}`.
- `backend/frontend_api_webview.go` — RPC `GetWebviewGpuPolicy` / `SetWebviewGpuPolicy`; поле `LinuxOnly: runtime.GOOS == "linux"` в wire-типе `WebviewGpuPolicyInfo`.
- `core/webviewgpu/policy.go` — канонический enum политики (общий, без ветвлений).
- Фронтенд: `frontend/src/components/settings/WebviewGpuPolicySettings.tsx` (секция Settings → General, `if (!isLinuxHost()) return null`), `frontend/src/api/webview.ts`, гейт поиска настроек `GENERAL_WEBVIEW_GPU_UNIT` в `frontend/src/components/settings/search/settingsSearchUnits.ts` (`gates: { linuxHost: true }`), флаг `linuxHost: isLinuxHost()` в `frontend/src/components/settings/SettingsModal.tsx`.
- Спека: `specs/domains/webview-gpu-policy.md`.

**Поведение по ОС.**

- **Linux**: политика читается один раз на запуск (`DeriveWebviewGpuRun`), передаётся в Wails как `linux.Options{WebviewGpuPolicy: …}`; env-переопределение валидируется и логируется (`webview GPU policy override`); настройка редактируется из UI; свежий `auto` без наблюдаемого stderr понижается до `never` (`WebviewGpuSourceAutoUnobserved`) — см. пункт 2.
- **macOS / Windows**: `webviewGpuPolicyOptions` возвращает `nil` (опция питает только WebKitGTK-фронтенд Wails); env-переопределение игнорируется с Debug-логом «webview GPU policy override ignored: Linux-only option». RPC работают и персистят состояние «безопасно», но UI-секция скрыта, в поиске настроек секция недоступна, `linux_only: false` в wire-ответе. Эквивалентного регулятора для WKWebView / WebView2 c0wrk не предоставляет (там webview всегда на движке ОС).

## 2. DMABUF-watchdog «серого окна» + авто-fallback + relaunch

**Что это.** Стартовое (30 c) сканирование stderr этого запуска на сигнатуры NVIDIA GBM/DMABUF-отказа («серое окно», wails#2977): при находке — пиннинг `auto`→`never` в `webview_state.json` (под RMW-блокировкой) и перезапуск приложения detached-процессом, чтобы свежий инстанс стартовал в software-рендеринге; ребёнок несёт `C0WRK_GPU_RELAUNCH_WAIT_LOCK=1` и ждёт освобождения single-instance-лока (`WaitForGpuRelaunchHandover`).

**Кодовые привязки.**

- `backend/webview_gpu_watchdog.go` — `NewWebviewGpuWatchdog` (`if goos != "linux" { return nil }` — watchdog никогда не взводится), `newWebviewGpuWatchdog`, `gpuDmabufFailureSignatures`, `GpuRelaunchWaitEnvVar`, `WaitForGpuRelaunchHandover`, `GpuRelaunchHandoverBudget`.
- `backend/webview_gpu_watchdog_relaunch_linux.go` — `relaunchDetachedSelf` (Setsid-отдельный ребёнок).
- `backend/webview_gpu_watchdog_relaunch_other.go` (`//go:build !linux`) — заглушка: `errors.New("webview GPU watchdog relaunch is Linux-only")`.
- Взведение в хосте: `main.go` (env `C0WRK_GPU_RELAUNCH_WAIT_LOCK` → `WaitForGpuRelaunchHandover` до single-instance-гейта; `ApplyWebviewGpuCrashFallback` и `webviewgpu.ApplyNvidiaExplicitSyncWorkaround` на старте; `Linux: desktop.WebviewGpuPolicyOptions(...)` в Wails-опциях), `desktop/webview_gpu_watchdog.go` (адаптер хоста `NewWebviewGpuWatchdogHost`), `desktop/app.go` (поле `webviewGpuWatchdog`, взводится на DomReady), `backend/frontend_api.go:663` — снимок запуска `DeriveWebviewGpuRun`.
- Спека: `specs/domains/webview-gpu-policy.md`.

**Поведение по ОС.**

- **Linux**: watchdog создаётся (`NewWebviewGpuWatchdog`) при свежем `auto`, отсутствии env-переопределения и наблюдаемом stderr; `Start()` на DomReady, детект → persist → relaunch → quit.
- **macOS / Windows**: `newWebviewGpuWatchdog` возвращает `nil` при `goos != "linux"` — детекция не применяется вовсе; компиляционно заглушенный `relaunchDetachedSelf` недостижим и при прямом вызове вернул бы ошибку «webview GPU watchdog relaunch is Linux-only».

## 3. Post-mortem fallback по фатальной Wayland-ошибке протокола

**Что это.** Следующий после краша запуск проверяет: умер ли предыдущий fresh-`auto`-запуск на фатальной ошибке протокола Wayland (маркеры `dispatching to Wayland display` + `Error 71 (`) — класс отказов, который in-run watchdog увидеть не может; при подтверждении — пиннинг `auto`→`never` до резолва политики этого запуска.

**Кодовые привязки.**

- `backend/webview_gpu_postmortem.go` — `ApplyWebviewGpuCrashFallback` (`if goos != "linux" { return }`), `previousRunDiedOnWaylandProtocolError`, маркеры `gpuWaylandProtocolErrorMarker`/`gpuWaylandEPROTO`.
- Спека: `specs/domains/webview-gpu-policy.md`.

**Поведение по ОС.**

- **Linux**: post-mortem выполняется на каждом старте до резолва политики (через `gpuFailureDetectionApplies`).
- **macOS / Windows**: `applyWebviewGpuCrashFallback` выходит сразу при `goos != "linux"` — поведение отсутствует.

## 4. NVIDIA-обход явной синхронизации (Wayland EGL)

**Что это.** Установка `__NV_DISABLE_EXPLICIT_SYNC=1` на процесс (и его WebKit-детей) на старте — обход баг-класса WebKitGTK/mutter shm-attach, который NVIDIA-драйвер убивает при включённой Wayland explicit sync. Операторское значение переменной не перезаписывается.

**Кодовые привязки.**

- `core/webviewgpu/nvidia.go` — `ApplyNvidiaExplicitSyncWorkaround` / `applyNvidiaExplicitSyncWorkaround` (`if goos != "linux" { return }`), константа `nvidiaDisableExplicitSyncEnvVar`.
- Вызов — на раннем старте приложения (там же, где армятся GPU-механизмы webview).
- Спека: `specs/domains/webview-gpu-policy.md`.

**Поведение по ОС.**

- **Linux**: переменная выставляется (если не задана окружением), Debug-лог «NVIDIA explicit-sync workaround applied».
- **macOS / Windows**: no-op — возврат сразу при `goos != "linux"`; переменная окружения не трогается.

## 5. Аппаратное ускорение векторного индекса (CUDA-13 / OpenVINO-флейворы)

**Что это.** Опциональные GPU-флейворы сборки с аппаратно-ускоренным ONNX Runtime для эмбеддера векторного индекса: CUDA 13 (NVIDIA) и OpenVINO (Intel GPU/NPU/CPU) как execution providers, «лестница» авто-выбора (CUDA → OpenVINO → CPU), выбор провайдера и GPU-устройства в Settings → Search → Indexing, определение флейвора установки для обновлений.

**Кодовые привязки.**

- Сборка/дистрибуция (только linux/amd64, fail-closed):
  - `Makefile` — цели `fetch-onnx-gpu` (CUDA 13) и `fetch-onnx-openvino` (manylinux-колесо `onnxruntime_ep_openvino`), `build-gpu`; обе цели при `UNAME_S/UNAME_M != Linux/x86_64` печатают ошибку и ничего не скачивают/не ставят; `ONNX_GPU_ARCHIVE`, `ONNX_OV_WHEEL`.
  - `build.ps1` — `build-gpu` / `fetch-onnx-gpu` «Linux x64 only -> fails closed on Windows».
  - `.github/workflows/release.yml` — артефакты `c0wrk-desktop-linux-amd64-cuda13.tar.gz` и `-openvino` только в job `build-linux` (macOS/Windows-джобы таких артефактов не публикуют).
  - `.github/workflows/ci.yml` — флейворные проверки только на linux-джобе (amd64).
- Обновления: `core/updater/flavor.go` — `CurrentFlavor`/`flavorFor` (`if goos != "linux" || goarch != "amd64" { return FlavorCPU }`), маркеры `libonnxruntime_providers_cuda.so` / `libonnxruntime_providers_openvino_plugin.so`; выбор одноимённого архивного ассета при апдейте.
- Эмбеддер: `core/vectorindex/embedding/onnx.go` — `ExecutionProviderCUDA`/`ExecutionProviderOpenVINO`/`ExecutionProviderAuto`, `buildSessionOptions` (без GOOS-гейта, но провайдеры требуют флейворных библиотек, которые распространяются только под linux/amd64); `core/vectorindex/embedding/openvino.go` — регистрация плагина `libonnxruntime_providers_openvino_plugin.so` («the flavor (and therefore this provider) is Linux-only today»).
- Перечисление устройств: `core/vectorindex/embedding/gpu_list.go` (`ListGPUDevices`: nvidia-smi → provider `cuda`, vulkaninfo → provider `openvino`), `gpu_list_vulkan.go`, `gpu_probe.go` (`GPUInUse`); RPC `backend/frontend_api_vector.go` — `ListVectorIndexGPUs`.
- Конфиг: `vector_index.execution_provider` / `vector_index.device_id` (`backend/config/config.go`).
- Фронтенд: `frontend/src/components/settings/VectorIndexSettings.tsx` — `const showControls = isLinuxHost()`; вне Linux секция рендерит muted-примечание + кроссплатформенный diagnostics-блок и не делает ни RPC монтирования, ни сохранения.
- Решения: `specs/decisions/046-cuda-release-artifact.md`, `specs/decisions/089-openvino-embedding-flavor.md`, ADR-045.

**Поведение по ОС.**

- **Linux (amd64)**: единственная платформа с GPU-флейворами — установка через `make fetch-onnx-gpu`/`fetch-onnx-openvino` (или готовые release-артефакты), выбор провайдера/устройства в UI, авто-лестница с CPU-fallback, апдейтер подбирает одноимённый флейвор-архив. (arm64 — CPU-флейвор; цели fail-closed.)
- **macOS / Windows**: GPU-флейворы не публикуются и не ставятся (Makefile/CI/build.ps1 — только linux/amd64); `CurrentFlavor` fail-closed возвращает `FlavorCPU`; UI-контролы провайдера/устройства скрыты (`isLinuxHost()`), RPC не вызываются; эмбеддер работает только на CPU. Комментарий UI: «Windows/macOS hardware acceleration is a separate future implementation».

## 6. Перечисление установленных шрифтов (`ListFontFamilies`)

**Что это.** RPC перечисления установленных семейств шрифтов (опционально только моноширинные) для пикеров шрифтов в Settings → Appearance.

**Кодовые привязки.**

- `backend/fontlist_linux.go` — `listFontFamilies` через `fc-list --format '%{family}\n'` (таймаут 5 c, `:mono`-паттерн для моноширинных).
- `backend/fontlist_other.go` (`//go:build !linux`) — заглушка: `errFontListUnavailable = errors.New("font family enumeration is only supported on Linux (fontconfig/fc-list)")`.
- `backend/fontlist.go` — парсер `parseFontFamilies` (кроссплатформенный).
- RPC-обёртка: `backend/frontend_api_system.go` — `ListFontFamilies` (поле `available` в ответе).
- Фронтенд: `frontend/src/api/fonts.ts` (`available: false` → пустой список), `frontend/src/components/settings/FontSettings.tsx`, `frontend/src/hooks/useSystemFonts.ts`.
- Спека: `specs/domains/fonts.md`.

**Поведение по ОС.**

- **Linux**: список через fontconfig; ошибки механизма → `available=false`.
- **macOS / Windows**: заглушка возвращает ошибку «font family enumeration is only supported on Linux (fontconfig/fc-list)» → RPC отдаёт `available=false`, фронтенд трактует перечисление как отсутствующее (пикеры деградируют).

## 7. Детект системных шрифтов рабочего стола (`GetSystemFonts`)

**Что это.** RPC чтения системных UI- и моноширинного шрифтов GNOME (`org.gnome.desktop.interface` `font-name`/`monospace-font-name`) для аффорданса «сбросить к системному шрифту» в Settings → Appearance.

**Кодовые привязки.**

- `backend/systemfont_linux.go` — `readSystemFonts` через `gsettings get` (таймаут 3 c на ключ).
- `backend/systemfont_other.go` (`//go:build !linux`) — заглушка: `errSystemFontUnavailable = errors.New("system font detection is only supported on Linux (GNOME/gsettings)")`.
- `backend/systemfont.go` — парсер `parseGnomeFontName` (Pango-описание → семейство; кроссплатформенный).
- RPC-обёртка: `backend/frontend_api_system.go` — `GetSystemFonts`.
- Фронтенд: `frontend/src/api/fonts.ts`, `frontend/src/hooks/useSystemFonts.ts`, `frontend/src/components/settings/FontSettings.tsx`.
- Спека: `specs/domains/frontend/fonts.md`.

**Поведение по ОС.**

- **Linux**: реальные значения при наличии gsettings (на KDE/bare WM — «no detectable system fonts», нормальный недоступный ответ).
- **macOS / Windows**: заглушка возвращает ошибку «system font detection is only supported on Linux (GNOME/gsettings)» → нулевой ответ, фронтенд скрывает соотв. элементы настроек шрифтов.

## 8. Управление временем жизни баннера системных уведомлений

**Что это.** Конфиг-ручка `notifications.banner_timeout_seconds` (−1 — решает демон, 0 — не исчезает, >0 — явные секунды, кламп до 86400) и одноимённый контрол в Settings → General: на Linux значение доходит до ОС как freedesktop `expire_timeout` D-Bus-параметра `Notify`.

**Кодовые привязки.**

- `backend/config/config.go` — `NotificationsConfig.BannerTimeoutSeconds *int` («Linux only — the freedesktop expire_timeout»), константы `NotificationBannerTimeout{DaemonDefault=-1,Never=0,MaxSeconds=86400}`.
- `desktop/notifications.go` — `expireTimeoutResolver`, `notificationExpireTimeoutMs` (резолвер с клампом/логами; вызывается только Linux-веткой `sendNotificationPlatform`).
- `desktop/notifications_linux.go` — передача `expireTimeoutMs` в D-Bus `Notify`.
- `desktop/notifications_notlinux.go` — не-Linux ветка: резолвер — «signature parity, never called».
- RPC: `backend/frontend_api_config.go` — `GetNotificationBannerTimeout` / `SetNotificationBannerTimeout`.
- Фронтенд: `frontend/src/components/settings/SystemNotificationSettings.tsx` — контрол времени жизни: «only reaches the OS on Linux … so the control is hidden there» (`if (!isWailsReady() || !isLinuxHost()) return` при чтении).
- Спека: `specs/domains/frontend/system-notifications.md`.

**Поведение по ОС.**

- **Linux**: параметр читается/пишется из Settings и применяется в каждом баннере (D-Bus `expire_timeout`); вне D-Bus-транспорта (fallback на Wails) — стандартное поведение демона.
- **macOS / Windows**: временем жизни баннеров управляют сами Notification Center’ы ОС, параметра у них нет; резолвер не вызывается никогда, RPC и конфиг-ключ существуют, но контрол в UI скрыт («rather than shown as a knob that does nothing»).

## 9. Дамп диагностического бандла по SIGUSR1

**Что это.** Обработчик `SIGUSR1`, пишущий тот же диагностический бандл, что и RPC `DumpDiagnostics` (стеки всех горутин, факты сборки/процесса, сессии, проекты, состояние MCP, каталоги скиллов/агентов, реестр векторного индекса) — канал диагностики зависшего окна из терминала. Коалесцирование (буфер на один дамп), взводится рано в Startup.

**Кодовые привязки.**

- `desktop/diagnostics_signal_unix.go` (`//go:build darwin || linux`) — `installDiagnosticsSignalHandler`, `startDiagnosticsSignalHandler`, `dumpDiagnosticsOnSignal`, `diagnosticsSignal = syscall.SIGUSR1`.
- `desktop/diagnostics_signal_other.go` (`//go:build !darwin && !linux`) — заглушка-ноу-оп: «the DumpDiagnostics RPC is the only bundle writer there».
- Фронтенд: `frontend/src/components/settings/diagnosticsHint.ts` — подсказка с рецептом `kill -USR1 <pid>` показывается только на локальных mac/Linux-хостах (на Windows текст не упоминает несуществующую команду).
- Спека: `specs/domains/diagnostics.md`.

**Поведение по ОС.**

- **Linux**: сигнал пишет бандл (`backend.FrontendAPILifecycle.WriteDiagnostics` с триггером `DiagnosticsTriggerSignal`), логирует путь/размер; Shutdown освобождает обработчик.
- **macOS**: то же (сигнал есть на darwin).
- **Windows**: SIGUSR1 не существует — `installDiagnosticsSignalHandler` — no-op-заглушка; бандл доступен только через RPC.

## 10. Захват сырого stderr (fd 1/2) в crashlog

**Что это.** Crash-логирование (`~/.c0wrk/logs/stderr.log` + маркер жизни `app.running.json`): на Unix дескриптор файла дампа **dup2-ится на fd 1 и fd 2**, поэтому сырые write(2)-выводы — Go-runtime panic/fatal-дампы и вывод нативных библиотек (WebKit, ONNX) — попадают в `stderr.log`. Это несущая часть доказательной ценности подсистемы (см. матрицу покрытия в спеке).

**Кодовые привязки.**

- `backend/crashlog/redirect_unix.go` (`//go:build darwin || linux`) — `redirectStdio` (dup2 на fd 1/2), `reraise` (восстановление disposition и повторная доставка сигнала).
- `backend/crashlog/redirect_windows.go` (`//go:build windows`) — `redirectStdio` переназначает только Go-переменные `os.Stdout`/`os.Stderr`: «Windows GUI processes have no C-level stderr to dup2 onto, so raw panic dumps are not capturable in-process»; `reraise` — `os.Exit(1)`.
- `backend/crashlog/crashlog.go` — `Install`, `Capture`, ротация `stderr.log`, баннеры запуска/выхода (общие для всех ОС).
- Спека: `specs/domains/crash-logging.md` (механизм, пункт 1, и Key Files).

**Поведение по ОС.**

- **Linux**: полный захват — runtime-дампы паник и фатальных ошибок, нативный вывод и сигнальные линии пишутся в `stderr.log`; истинная причина смерти по сигналу сохраняется через re-raise.
- **macOS**: то же самое (тот же `redirect_unix.go`).
- **Windows**: **функционально урезано** — переназначаются только Go-уровневые переменные; сырые panic-дампы и вывод нативных библиотек в `stderr.log` не попадают (доказательство аномального выхода остаётся через маркер жизни и exit-баннер). Re-raise невозможен — обычный `os.Exit(1)`.

## 11. Предполётная проверка свободного места (tool-manager)

**Что это.** Перед загрузкой/установкой управляемого инструмента (`rg`, `uv`, `markitdown`) — проверка достаточности свободного места на томе (`statfs`), чтобы падать с понятной ошибкой до долгой загрузки.

**Кодовые привязки.**

- `core/toolmanager/manager_diskcheck_unix.go` (`//go:build !windows`) — `checkDiskSpace` через `syscall.Statfs` (`Bavail × Bsize`, best-effort).
- `core/toolmanager/manager_diskcheck_windows.go` (`//go:build windows`) — no-op-заглушка: «checkDiskSpace is a no-op on Windows … os.Create fails with a clear "disk full" instead».
- Спека: `specs/domains/tool-manager.md` / `specs/decisions/010-tool-manager.md`.

**Поведение по ОС.**

- **Linux** (и macOS): проверка выполняется; при нехватке — явная ошибка «only N MB free (need at least M MB)» до скачивания.
- **Windows**: no-op — проверка отсутствует, нехватка места проявляется позже ошибкой записи/скачивания.

## 12. Восстановление POSIX-имён из архива сессии

**Что это.** Импорт архива сессии (`RestoreFiles`): записи с именами, легальными на POSIX (например `report_10:30.md`), на POSIX-ОС восстанавливаются полностью.

**Кодовые привязки.**

- `backend/sessionexport/archive.go` — `entryNamePlatformLegal`, `platformForbiddenNameChars` (`\:` только на Windows), `windowsNameRules`, `windowsReservedDeviceNames` (con/prn/aux/nul/com1-9/lpt1-9), warn-and-skip класс в `RestoreFiles` («entry … skipped: file name not supported on this platform»).
- Спека: раздел restore в `specs/domains/` (session lifecycle); комментарий в коде — «an archive exported on POSIX may legitimately carry a file named report_10:30.md».

**Поведение по ОС.**

- **Linux** (и macOS): любая POSIX-легальная запись архива восстанавливается как есть.
- **Windows**: **функционально урезано** — записи, чьи имена содержат `:`/`\` или совпадают (без учёта регистра/расширения) с зарезервированными DOS device-именами, пропускаются с предупреждением; остальные восстанавливаются.

---

## Исключено по критериям (реализовано везде разными механизмами)

Повторная ревизия не должна заносить эти пункты в список: возможность есть на **всех трёх** ОС, различается только механизм.

| Возможность | Механизм по ОС | Привязки |
| --- | --- | --- |
| Системный трей (иконка, меню, minimize-to-tray) | Linux: SNI/D-Bus (`systray` + пробы `trayHostProbe`/`trayMountProbe`); Windows: Shell_NotifyIcon; macOS: AppKit (нативный контроллер) | `desktop/tray.go`, `desktop/tray_other.go`, `desktop/tray_darwin.go` |
| Тёмная/светлая иконка трея | Linux: watcher xdg-desktop-portal color-scheme; Windows: `SetIcon`+`SetDarkModeIcon`; macOS: чтение appearance | `desktop/tray_theme.go`, `desktop/tray.go` (`pushIconsLocked`) |
| Подъём/фокус окна (трей, клик по баннеру) | Linux: X11 EWMH pager-активация с fallback gtk_window_present; macOS: dock-tile restore + raise; Windows: Show + Restore | `desktop/app.go` (`showWindow`), `desktop/window_activation_linux.go` / `_notlinux.go` |
| Транспорт системных уведомлений (баннер + клик) | Linux: собственный D-Bus-транспорт org.freedesktop.Notifications с fail-soft fallback на Wails; macOS/Windows: штатный Wails-runtime | `desktop/notifications_linux.go` / `notifications_notlinux.go`, `desktop/notifications.go` |
| Терминал (PTY) | Linux/macOS: openpty; Windows: ConPTY | `core/terminal/manager.go` / `manager_windows.go` |
| Shell-инструмент агента | Linux/macOS: `bash_exec`; Windows: `posh_exec` (+ flowsh-анализ для обоих) | `core/tools/shelltool_unix.go` / `shelltool_windows.go`, `core/prompts/shell_tool_unix.go` / `shell_tool_windows.go` |
| OS-keyring для секретов провайдеров | Linux: Secret Service; macOS: login keychain; Windows: Credential Manager (различается только текст подсказки при ошибке) | `backend/providerauth/store.go` (`keyringHint`) |
| Буфер обмена (текст/изображение/файлы) | Linux: wl-paste/xclip; macOS: osascript/NSPasteboard; Windows: собственная реализация | `backend/session/clipboard_{linux,darwin,windows}.go` |
| Показ в файловом менеджере (reveal) | macOS: `open -R`; Windows: `explorer /select,`; Linux: `xdg-open` (на Linux без выделения — урезание Linux-стороны, не наоборот) | `backend/frontend_api_workspace_fsops.go` (`DefaultRevealOpener`) |
| Физическая память для AUTO-лимита векторного индекса | Linux: `/proc/meminfo`; macOS: sysctl `hw.memsize`; Windows: gopsutil | `core/memlimit/memlimit_ram_*.go` |
| Single-instance lock | Unix: `flock`; Windows: `LockFileEx` | `core/instancelock/lock_unix.go` / `lock_windows.go` |
| Ретраи транзитных отказов спавна/удаления бинарников tool-manager | Unix: ETXTBSY; Windows: ERROR_ACCESS_DENIED/SHARING_VIOLATION/LOCK_VIOLATION (антивирус) | `core/toolmanager/probe_transient_other.go` / `probe_transient_windows.go`, `remove_transient_other.go` / `remove_transient_windows.go` |
| Распознавание EADDRINUSE (bind) | Unix: errno EADDRINUSE; Windows: Winsock 10048 | `backend/providerauth/isaddrinuse_unix.go` / `isaddrinuse_windows.go` |
| Lock-gate лексического индекса | Unix: `flock`; Windows: `LockFileEx` | `core/vectorindex/lexical/lockgate_*.go` |
| Liveness-проба pid (crashlog) | Unix: `kill(0)`; Windows: `OpenProcess` | `backend/crashlog/process_unix.go` / `process_windows.go` |
| Запуск staged-updater’а | Linux: Setsid-детач; macOS: LaunchServices `open -n`; Windows: обычный detached-стартап + reap | `backend/updater_detach_{darwin,linux,windows}.go` |
| Установка обновления | Linux: swap дерева установки; Windows: свой инсталлер; macOS: .app-bundle | `core/updater/installer_{darwin,linux,windows}.go`, `installer_launchpath_other.go` |
| Имя ONNX-библиотеки / PATH-разделитель / разделители путей / env терминала | `.so`/`.dylib`/`.dll`; `:`/`;`; `/`/`\` | `backend/modelpaths.go`, `core/builder_mcp.go` (`stdioPATHKey`), `frontend/src/lib/mcpPathExtensions.ts`, `frontend/src/lib/fileTreeNames.ts` |
| Открытие URL в системном браузере (OAuth) | macOS: `open`; Windows: `rundll32 url.dll,FileProtocolHandler`; Linux: `xdg-open` | `backend/providerauth/oauth.go` (`DefaultBrowserOpener`, `hostOS`) |
| Неявные временные корни допустимых путей сессии | Unix: `/tmp` + os.TempDir(); Windows: os.TempDir() + `%SystemRoot%\Temp` | `backend/session/manager_execution.go` (`implicitTempRoots`) |
| Именование бинарников/обёрток/ассетов инструмента и апдейта | Unix: `c0wrk-updater`, shell-обёртка `#!/bin/sh`; Windows: `.exe`/`.cmd`; архив-нейминг `<goos>-<goarch>` | `core/toolmanager/install.go`, `manager.go` (`binaryPath`), `platform.go`, `python_pin.go`, `core/updater/installer.go` (`stagingUpdaterName`), `core/updater/assets.go` (`CurrentPlatform`) |
| Семантика exec-bit для git-хуков | Unix: проверка `Perm&0111`; Windows: любой существующий файл хука исполняем | `core/workspace/gitcommitsuppress.go` (`hookIsExecutable`) |
| Cmd/Ctrl-модификаторы хоткеев, CodeMirror-кеймапы | macOS: Cmd; Windows/Linux: Ctrl (плюс свои редо-биндинги) | `frontend/src/hooks/useCtrlWheelScale.ts`, `useTabHotkeys.ts`, `frontend/src/lib/cmChatKeymap.ts` |
| Загрузка shell-env при старте | macOS-only механизм (Finder не наследует env); Linux/Windows не нуждаются | `backend/config/shell_env.go` |

## Исключено по критериям (обратная асимметрия — реализовано НЕ на Linux)

Возможности, которых на Linux нет, а на других ОС есть (в список не входят по определению критериев):

- Меню приложения (AppKit) — `desktop/appmenu_darwin.go` / `appmenu_other.go` (не-macOS: nil).
- Dock-тайл (hide-to-tray / restore) — `desktop/dock_darwin.go` / `dock_other.go`.
- Хуки power-wake / восстановления WKWebView — `desktop/powerstate_darwin.go` / `powerstate_other.go`.
- SIGSEGV-сигнатура main-loop после краха — `desktop/native_crash_darwin.go` / `native_crash_other.go`.
- Запрос/проверка авторизации уведомлений ОС (UNNotificationCenter) — `desktop/notifications.go` (`notificationAuthorizationPlatform == "darwin"`; Linux/Windows всегда granted).
- Детект сетевых/облачных томов конфиг-директории — `backend/storageprobe/statfs_darwin.go` / `statfs_windows.go` / `statfs_other.go` (Linux — нейтральный no-op).
- Скрытие консоли дочерних процессов — `internal/sysproc/sysproc_windows.go` (только Windows).
- Загрузка shell-окружения (см. таблицу выше — macOS-механизм).

## Кросс-платформенные «Linux-only» упоминания, не являющиеся возможностями

- Build-тег `webkit2_41` (Makefile/`dev-desktop`, CI) — требование webkit2gtk-4.1 для Wails на Ubuntu 24.04+: механизм сборки, не пользовательская возможность; на macOS/Windows тег не нужен.
- `desktop/csp.go` / `desktop/csp_dev.go` — пара `//go:build !dev`/`dev`, не платформенная (dev/prod), упомянута для полноты перебора build-тегов.
- Тестовые файлы `*_unix_test.go`/`*_windows_test.go` (FIFO-безопасность, exec-bit, кейс-инсенситивность FS, POSIX-права 0600, shell-имена `bash_exec`/`posh_exec` в `core/modelprofiles/compact_descriptions_*_test.go`, PTY-промоция сессии) — покрывают платформенные различия поведения, сама функциональность реализована везде.
- Поля GOOS/GOARCH в телеметрии (`backend/providerauth/device_headers.go`, `backend/frontend_api_diagnostics.go`) — передача фактов, не ветвление поведения.
- Атомный no-replace rename: платформенные сисвызовы (renameat2/renamex_np/MoveFileEx) **не используются ни на одной ОС** — везде advisory Lstat-проверка перед os.Rename (`backend/frontend_api_workspace_fsops.go` `RenameEntry`); асимметрии нет.
- Комментарий про RLIMIT_AS в встраиваемом Python-скрипте markitdown (`core/markitdown/driver.go`) — свойство Python-runtime управляемого uv-интерпретатора, не c0wrk-возможность; скрипт идентичен на всех ОС.
- **Граница обзора — SDK fl1nt** (`/Users/vkochetkov/Repositories/fl1nt`, подключён через go.work; в `go.mod` c0wrk пинится опубликованная версия): ревизия охватывает репозиторий c0wrk. Платформенные пары fl1nt — механизмы/эквивалентные фолбэки, не Linux-возможности c0wrk: `bash_exec`/`posh_exec` (`tools/builtins/bash.go`/`posh.go`), effective-access X_OK при dial-time резолве stdio-команд MCP (`tools/mcp/stdio_access_unix.go`/`_other.go` — на не-Unix осознанный фолбэк на permission-биты, как в findExecutable), advisory-lock appendcodec (`appendcodec/lock_*.go`), errno-маппинги (`llm/errno_*.go`, `pathutil/errnametoolong_*.go`), O_NOFOLLOW-эквиваленты (`safeio/open_*.go`), symlink-invalidpath (`tools/symlink_invalidpath_*.go`), Windows job objects (`sysproc/job_windows.go`), фильтр stdio-env и PATH-мерджинг по ОС (`tools/mcp/server.go`, `stdio_path.go`), null-device и case-fold ключей реестра (`tools/harmless_paths.go`, `appendcodec/writer.go`).

---

## Кандидаты на перенос на другие ОС

Раздел построен на основе сводной таблицы: для каждой Linux-возможности оценено, имеет ли смысл её реализация на остальных целевых ОС. Критерий включения: на целевой ОС существует **технически реализуемый механизм** и перенос закрывает реальную потребность (деградация UX, потеря данных, недоступная диагностика). Обозначения в ячейках: **да — …** (перенос целесообразен, указан возможный механизм), **ограниченно/частично — …** (перенос возможен не в полном объёме), **уже есть** (unix-механизм уже покрывает и macOS — см. сводную таблицу), **—** (перенос нецелесообразен, причина указана в ячейке). № — номер пункта ревизии; пропущенные номера 2–4 объяснены после таблицы.

| № | Возможность | macOS | Windows | Ценность переноса |
| --- | --- | --- | --- | --- |
| 1 | Политика аппаратного ускорения webview (GPU policy) | — у WKWebView нет публичного регулятора GPU-рендеринга | да — WebView2 `CoreWebView2EnvironmentOptions.AdditionalBrowserArguments` (`--disable-gpu` и др.); env-override и `webview_state.json` уже кроссплатформенны, меняется только передача опции в Wails | средняя: операторский рычаг при GPU-отказах рендеринга WebView2 («чёрное/белое окно»); сейчас решается только ручной правкой аргументов браузера |
| 5 | Аппаратное ускорение векторного индекса | да — CoreML EP (Apple Silicon, вплоть до Neural Engine) | да — DirectML EP (любой DX12-адаптер) и/или CUDA EP для NVIDIA | высокая: ускорение индексации и семантического поиска — самая весомая асимметрия; но и самый большой объём работ — флейворы сборки/релиза/апдейтера (`flavorFor`, ассеты, CI), расширение `gpu_list`, снятие `isLinuxHost()`-гейта UI |
| 6 | `ListFontFamilies` — перечисление установленных шрифтов | да — CoreText (системная коллекция `CTFontCollection` + `kCTFontFamilyName`) | да — DirectWrite (`IDWriteFactory::GetSystemFontCollection`) либо GDI `EnumFontFamiliesEx` | высокая при малых затратах: вне Linux пикеры шрифтов деградируют (RPC отдаёт `available=false`) |
| 7 | `GetSystemFonts` — детект системных шрифтов | да — CoreText UI-шрифты (`CTFontCreateUIFontForLanguage`: system/fixed-pitch) | да — `SystemParametersInfo(SPI_GETNONCLIENTMETRICS)` → `lfMessageFont`; моно — дефолт консоли | средняя: возвращает аффорданс «сбросить к системному шрифту» в Settings → Appearance |
| 8 | Управление временем жизни баннера уведомлений | — UNUserNotificationCenter не даёт управлять временем жизни | ограниченно — точные секунды выражают только WinRT `AppNotification.Expiration`/`ToastNotification.ExpirationTime`; транспорт Wails (go-toast) умеет лишь `short`/`long`, нужен собственный транспорт — как D-Bus на Linux | низкая: хранением баннеров на Windows управляет Action Center; браться только вместе с заменой транспорта |
| 9 | Дамп диагностики по сигналу (SIGUSR1) | уже есть | да — альтернативный канал без сигналов: CLI-флаг (`--dump-diagnostics`) или именованный event/pipe; PID живого инстанса уже доступен в маркере `app.running.json` (`runRecord.PID`) | средняя: на Windows RPC — единственный канал и он недоступен при зависшем окне; единый операторский рецепт на всех ОС |
| 10 | Захват сырого stderr (fd 1/2) в crashlog | уже есть | частично — `SetStdHandle(STD_OUTPUT/STD_ERROR_HANDLE)` на хэндл файла дампа рано на старте + `AttachConsole(ATTACH_PARENT_PROCESS)` при запуске из консоли; полного аналога dup2 нет (ограничение зафиксировано в `redirect_windows.go`) | средняя: частичный захват нативного вывода (WebView2, ONNX) повысит доказательную ценность crashlog |
| 11 | Предполётная проверка свободного места (tool-manager) | уже есть | да — `GetDiskFreeSpaceExW` (`golang.org/x/sys/windows`) | высокая при тривиальных затратах: явная ранняя ошибка вместо позднего сбоя скачивания |
| 12 | Восстановление POSIX-имён из архива сессии | уже есть | да — санитизация имени (замена `:`/`\`, префикс для DOS-reserved имён) + отчёт переименований вместо warn-and-skip | высокая: устраняет потерю записей при переносе архива между ОС |

Приоритизация при планировании: № 12, 11, 6, 7 — дёшево и закрывает потерю данных и деградацию UX; № 5 — максимальный эффект, но крупнейший объём работ (цепочка сборка → дистрибуция → апдейтер); № 9, 10, 1 — диагностика и стабильность; № 8 — опционально и только вместе с заменой транспорта уведомлений.

### Перенос нецелесообразен

- **№ 2 (DMABUF-watchdog) и № 3 (post-mortem Wayland EPROTO)** — классы отказов привязаны к стеку WebKitGTK + Wayland и на WKWebView/WebView2 не возникают (краши GPU-процесса Chromium самолечатся рестартом процесса); детектировать и fallback-ать нечего.
- **№ 4 (NVIDIA-обход явной синхронизации)** — переменная `__NV_DISABLE_EXPLICIT_SYNC` действует только в NVIDIA-драйвере Linux под Wayland/EGL; на других ОС она ничего не делает.
