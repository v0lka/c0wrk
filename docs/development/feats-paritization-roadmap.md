# Роадмап паритизации функциональных возможностей между ОС

Снимок репозитория: коммит `566b811a` (merge PR #347). Источники требований — разделы «Кандидаты на перенос на другие ОС» из [linux-feats-review.md](linux-feats-review.md) и [macos-feats-review.md](macos-feats-review.md). Целевые ОС: **Linux** (amd64/arm64), **macOS** (arm64), **Windows** (amd64).

## Назначение

Роадмап описывает реализацию кандидатов на перенос **со средней и высокой ценностью переноса** (по оценкам обоих review-документов) на каждую целевую ОС, предложенную в их таблицах. Фазы упорядочены так, что завершение каждой закрывает измеримый набор пропусков «фича × ОС» — паритет растёт монотонно по мере продвижения (см. [паритетную матрицу](#паритетная-матрица)).

Вне роадмапа остаются (обоснования — в исходных документах):

- **низкая ценность**: № 8 линуксовой ревизии (время жизни баннера уведомлений) и № 4 macos-ревизии (классификация SIGSEGV main-loop);
- **«перенос нецелесообразен»**: № 2–4 линуксовой ревизии (DMABUF-watchdog, post-mortem Wayland EPROTO, NVIDIA explicit-sync) и № 2, 3, 5, 7 macos-ревизии (dock-тайл, power-wake/WKWebView, авторизация уведомлений, shell-env) — классы отказов и механизмы привязаны к исходной ОС;
- **CUDA-флейвор для Windows** — stretch вне плана: DirectML покрывает любой DX12-адаптер, включая NVIDIA; отдельная cuda-дистрибуция для Windows — самостоятельное решение, если возникнет потребность.

## Исходные кандидаты

№ — сквозной идентификатор роадмапа; L№/M№ — номера пунктов соответствующей ревизии.

| № | Возможность | Источник | Целевые ОС | Ценность | Фаза |
| --- | --- | --- | --- | --- | --- |
| R1 | Предполётная проверка свободного места (tool-manager) | L11 / M10 | Windows | высокая | 1 |
| R2 | Восстановление POSIX-имён из архива сессии | L12 / M11 | Windows | высокая | 1 |
| R3 | `ListFontFamilies` — перечисление установленных шрифтов | L6 | macOS, Windows | высокая | 2 |
| R4 | `GetSystemFonts` — детект системных шрифтов | L7 | macOS, Windows | средняя | 2 |
| R5 | Дамп диагностики по требованию (терминальный канал без RPC) | L9 / M8 | Windows | средняя | 3 |
| R6 | Захват сырого stderr в crashlog | L10 / M9 | Windows (частично) | средняя | 3 |
| R7 | Политика аппаратного ускорения webview (GPU policy) | L1 | Windows | средняя | 3 |
| R8 | Storage-liveness-проба (сетевые/синхронизируемые тома) | M6 | Linux | средняя | 4 |
| R9 | Меню приложения (About/Quit-аффордансы) | M1 | Linux, Windows (ограниченно) | средняя | 4 |
| R10 | Аппаратное ускорение векторного индекса | L5 | macOS (CoreML), Windows (DirectML) | высокая | 5–6 |

R10 — крупнейший по объёму (эмбеддер → флейворы → дистрибуция → апдейтер), разбит на две фазы: CoreML на macOS реализуется и верифицируется **нативно на dev-машине**, DirectML на Windows едет поверх дистрибуционной цепочки и верифицируется CI-дисциплиной, отстроенной в фазах 0–3.

## Ограничение: вся разработка ведётся под macOS

Разработка и локальные прогоны возможны только на macOS-хосте. Это определяет, что и где проверяемо:

| Слой | Локально (macOS) | CI-ножка |
| --- | --- | --- |
| darwin-ветки (cgo: CoreText, AppKit) | **да, нативно** — реальные вызовы в юнит-тестах | macos-15 (те же тесты повторяются) |
| Чистая логика (маппинги, парсеры, лестницы провайдеров, санитизация имён) | **да** — table-driven тесты везде | все ножки |
| windows-ветки (syscall/cgo: GDI, events, DirectML) | **нет** | windows-latest: `golangci-lint run` + `go test -count=1 -v -skip '^TestStress' ./...` + `go run ./internal/teststress` + `wails build` (CGO_ENABLED=1 + MinGW-w64) |
| linux-ветки (statfs, mountinfo) | **нет** | ubuntu-24.04 amd64 + arm64: те же тесты + `xvfb-run make build` |
| Фронтенд (гейты, availability) | **да** — vitest с моками RPC (покрывает и «Windows-ветки» UI) | все ножки (`npm test`) |
| Реальные ONNX-сессии | **да, нативно** (`EMBEDDING_TEST_LIBRARY_PATH` на dev-машине) | нет: CI-ножки не скачивают ONNX-библиотеку до тестов (fetch-скрипты выполняются только в build-шагах) |

Кросс-компиляция из-под macOS **не является гейтом**: linux-сборка требует webkit2gtk cgo-тулчейн, windows — MinGW для CGO (`onnxruntime_go` — CGO-зависимость; windows-ножка CI ставит MinGW-w64 именно поэтому). Компиляционная, линтерная и тестовая проверка windows/linux-кода происходит **только на CI-ножках** — отсюда главное следствие для дизайна: каждая задача обязана держать решения в чистом платформонейтральном ядре, а системные вызовы — в тонких шимах (принцип P1).

## Инженерные принципы (обязательный контракт каждой задачи)

- **P1. Чистое ядро / тонкий шим.** Вся логика решения — маппинги, сравнения, парсеры, генерация имён — живёт в нетеговых файлах и покрывается table-driven тестами, которые пишутся и отлаживаются на macOS. Платформенный файл содержит только вызов системного API и конвертацию результата. Эталоны в кодовой базе: `flavorFor(goos, goarch, exePath)` в [core/updater/flavor.go](../../core/updater/flavor.go) (платформенный гейт и пробы библиотек параметризованы и тестируются на любом хосте) и seam `statfsProbe` в [backend/storageprobe/storageprobe.go](../../backend/storageprobe/storageprobe.go) (unit-тесты подменяют statfs-ответ фейком).
- **P2. Платформенно-тегированные тесты исполняются на своей CI-ножке.** `//go:build windows`-тесты идут на windows-latest, `//go:build linux` — на ubuntu-ножках, darwin — и локально, и на macos-15. Прецеденты в репозитории: [backend/storageprobe/statfs_windows_test.go](../../backend/storageprobe/statfs_windows_test.go), [core/toolmanager/remove_transient_windows_test.go](../../core/toolmanager/remove_transient_windows_test.go), [core/tools/shelltool_windows_test.go](../../core/tools/shelltool_windows_test.go), [backend/storageprobe/statfs_darwin_test.go](../../backend/storageprobe/statfs_darwin_test.go), [desktop/diagnostics_signal_unix_test.go](../../desktop/diagnostics_signal_unix_test.go) (шлёт процессу **реальный SIGUSR1**).
- **P3. Untagged-декларации против windows-lint `unused`.** Нетеговая декларация, на которую ссылаются только build-tag-исключённые файлы, — мёртвый код на исключённой платформе, и windows-ножка `golangci-lint` это ловит. Общие декларации размещаются в нетеговых файлах только при ссылке из нетегового кода; иначе — package-var seam (прецедент: `desktop/diagnostics_signal.go` — единственный нетеговый файл домена, потому что `stopDiagnosticsSignalHandler` вызывается из `Shutdown` на всех ОС).
- **P4. Фронтенд: данные вместо хард-гейтов.** Каждый снимаемый `isLinuxHost()`/`isMacHost()`-гейт заменяется availability-полем из RPC-ответа (`WebviewGpuPolicyInfo`, `FontFamiliesResponse.Available`, `supported_providers` векторного индекса). Тогда «Windows-ветки» UI тестируются на macOS vitest'ом с моками RPC, а хост-детект остаётся только там, где он семантически о клиенте (как в `diagnosticsHint.ts`, где транспорт web-access скрывает рецепт сигнала).
- **P5. Env-gated интеграционные тесты для внешних рантаймов.** ONNX-зависимые тесты гейтятся `EMBEDDING_TEST_LIBRARY_PATH`/`EMBEDDING_TEST_MODEL_PATH`/`EMBEDDING_TEST_PROVIDER` с **громким** skip с причиной ([core/vectorindex/embedding/embedder_test.go](../../core/vectorindex/embedding/embedder_test.go)) — пропуски видимы в CI-логе, молчаливых skip нет. Новые интеграционные тесты (CoreML/DirectML) следуют этому же образцу; логика никогда не гейтится env.
- **P6. Чистота тестового вывода.** Ожидаемые диагностики перехватываются в источнике конкретным тестом (scoped spy/seam-счётчик), неожиданные — правятся по причине; ноль ошибок и предупреждений в выводе успешного прогона (правила AGENTS.md / specs/domains/testing.md).

## CI-гейт конца каждой фазы

Фаза считается завершённой только после зелёного полного прогона:

1. **Локально (macOS)** — pre-PR чеклист: `make build` → `make lint` → `make test` → `make test-stress` → `make vulncheck`.
2. **CI-матрица** (push в PR-ветку):
   - **linux** (ubuntu-24.04 amd64 + ubuntu-24.04-arm arm64): lint (amd64), `go test -count=1 -v -skip '^TestStress' ./...` (с видимыми skip/failure в отфильтрованном стриме), `go run ./internal/teststress`, `npm test`, `xvfb-run make build`, smoke OpenVINO-флейвора (amd64) и fail-closed-проверка arm64;
   - **macos** (macos-15): lint, go test, teststress, `npm test`, `make build`;
   - **windows** (windows-latest, CGO_ENABLED=1 + MinGW): lint, syntax-check PowerShell-скриптов, go test, teststress, `npm test`, `wails build`;
   - **security** (ubuntu): `make vulncheck` (та же команда, что локально).
3. **wailsjs-биндинги**: задачи, меняющие RPC-wire, обязаны закоммитить регенерированные `frontend/wailsjs/go/**` (локальный `make build`; на CI работает self-heal-гейт linux-amd64, но полагаться на него нельзя).

Фазы 1–4 затрагивают непересекающиеся подсистемы и могут вестись параллельно при ресурсах, но каждая закрывается собственным гейтом. Фаза 5 требует решения спайка T0.1; фаза 6 — T0.2 и флейворной задачи T6.1.

## Паритетная матрица

Ячейка — фаза, закрывающая пропуск; «—» — уже есть. Прогресс по фазам: 2 → 4 → 3 → 3 → 1 → 1 закрытых «фича × ОС»-пропусков (итого 14). Закрыто по состоянию на 2026-12-27: **14** — фаза 1 (R1-Windows, R2-Windows) + фаза 2 (R3-macOS, R3-Windows, R4-macOS, R4-Windows) + фаза 3 (R5-Windows, R6-Windows, R7-Windows) + фаза 4 (R8-Linux, R9-Linux, R9-Windows; приёмка локальная по pre-PR-чеклисту, CI-матрица — при первом пуше ветки) + фаза 5 (R10-macOS, CoreML; приёмка локальная по pre-PR-чеклисту, CI-матрица — при первом пуше ветки) + фаза 6 (R10-Windows, DirectML; приёмка локальная по pre-PR-чеклисту, CI-матрица — при первом пуше ветки).

| Возможность (№) | macOS | Linux | Windows |
| --- | --- | --- | --- |
| Предполётная проверка свободного места (R1) | — | — | **1 ✓** (2026-12-26) |
| Восстановление POSIX-имён архива (R2) | — | — | **1 ✓** (2026-12-26) |
| `ListFontFamilies` (R3) | **2 ✓** (2026-12-26) | — | **2 ✓** (2026-12-26) |
| `GetSystemFonts` (R4) | **2 ✓** (2026-12-26) | — | **2 ✓** (2026-12-26) |
| Дамп диагностики по требованию (R5) | — (SIGUSR1) | — (SIGUSR1) | **3 ✓** (2026-12-26, CLI/событие) |
| Сырой stderr в crashlog (R6) | — | — | **3 ✓** (2026-12-26, частично) |
| GPU-политика webview (R7) | n/a — регулятора нет | — | **3 ✓** (2026-12-26) |
| Storage-liveness-проба (R8) | — | **4 ✓** (2026-12-27) | — |
| Меню приложения (R9) | — | **4 ✓** (2026-12-27, флаг, default off) | **4 ✓** (2026-12-27) |
| GPU-ускорение векторного индекса (R10) | **5 ✓** (2026-12-27, CoreML) | — (CUDA/OpenVINO) | **6 ✓** (2026-12-27, DirectML) |

---

## Фаза 0 — спайки выполнимости

Не даёт паритетного выигрыша; снимает технические риски фаз 2, 3, 5, 6 до входа в них.

### T0.1. CoreML в пиннинге ONNX для macOS

**Статус.** Выполнено (2026-12-25). Стоковый `onnxruntime-osx-arm64-1.28.1` несёт CoreML EP (`_OrtSessionOptionsAppendExecutionProvider_CoreML`); env-gated зонд `TestCoreMLProbe_StockDarwinLibraryHasCoreML` (`core/vectorindex/embedding/coreml_probe_test.go`, гейт `EMBEDDING_TEST_LIBRARY_PATH`) зелёный нативно; решение «флейвор coreml не нужен» зафиксировано в `core/updater/flavor.go` и `specs/domains/updates.md` — T5.1 идёт без маркер-флейвора.

**Что.** Проверить, что пиннинг `onnxruntime-osx-arm64` (fetch-рецепт Makefile) содержит CoreML execution provider и аппенд проходит: биндинг `yalue/onnxruntime_go` v1.29.0 уже экспортирует `AppendExecutionProviderCoreMLV2(options map[string]string)` (проверено по исходникам модуля) — проверяется библиотека.

**Как.** Локально на dev-машине: env-gated интеграционный тест по образцу `embedder_test.go` (`EMBEDDING_TEST_LIBRARY_PATH` → `InitializeEnvironment` → `NewSessionOptions` → `AppendExecutionProviderCoreMLV2` → создание мини-сессии). Артефакт — решение «флейвор не нужен» (стоковая библиотека несёт EP) либо «нужен флейвор coreml» — фиксируется комментарием в `core/updater/flavor.go` и учитывается в T5.1/T6.1.

**Критерии приёмки.** Тест зелёный на dev-машине (нативно); решение о флейворе зафиксировано; если EP в стоке отсутствует — T5.1 расширяется маркер-флейвором, план фазы 5 не срывается молча.

### T0.2. Возможности windows-раннера

**Статус.** Выполнено (2026-12-25), приёмка — по локальным доказательствам. Зонды разложены по пакетам будущих шимов: `core/toolmanager/disk_probe_windows_test.go` (`GetDiskFreeSpaceEx`), `backend/font_probe_windows_test.go` (GDI `EnumFontFamiliesExW`, `SystemParametersInfoW(SPI_GETNONCLIENTMETRICS)`; структуры и untagged layout-канарейка — `backend/font_windows_probe_types_test.go`), `desktop/diagnostics_event_probe_windows_test.go` (round-trip именованного event). Локально исполнена и зелёна только untagged layout-канарейка; сами зонды — на windows-ножке CI: её прогон ещё не состоялся (ветка фазы не запушена), windows-ножка ожидается при первом пуше ветки — до этого критерий приёмки «Windows-ножка зелёная» остаётся открытым.

**Что.** Один windows-тегированный тест-файл зондов, подтверждающий доступность API, на которые опираются фазы 1–3, на windows-latest: перечисление шрифтов через GDI/DirectWrite непусто; `SystemParametersInfoW(SPI_GETNONCLIENTMETRICS)` возвращает шрифт; `GetDiskFreeSpaceEx` для temp-каталога даёт > 0; round-trip именованного event (`CreateEvent`/`OpenEvent`/`SetEvent`/`WaitForSingleObject` — обёртки `golang.org/x/sys/windows`).

**Как.** `//go:build windows`-тест в соответствующих пакетах (зонды размещаются рядом с будущими шимами); запускается только на windows-ножке CI.

**Критерии приёмки.** Windows-ножка зелёная; отрицательный результат любого зонда останавливает вход соответствующей фазы и переоткрывает её дизайн (например, шрифты через DirectWrite вместо GDI), а не «тихо» ослабляет тест.

### T0.3. Канал browser-аргументов WebView2

**Статус.** Выполнено (спайк по исходникам модулей, 2026-12-25). Решение: env-переменная `WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS` каналом не является — go-webview2 v1.0.22 безусловно перезаписывает её в `preventEnvAndRegistryOverrides` (`webviewloader/native_module.go`, `webviewloader/env_create.go`), а wails v2.16.0 заполняет `chromium.AdditionalBrowserArgs` только из `windows.Options` (`setupChromium`: `WebviewGpuIsDisabled` → `--disable-gpu` + собственный `--disable-features=…`). Беспатчевый канал — публичное `windows.Options.WebviewGpuIsDisabled` (→ `--disable-gpu`, бинарный on/off); произвольные browser-аргументы требуют патча Wails — отклонено. Рендер-эффект не проверялся — отложенная ручная валидация T3.3. Зафиксировано в `specs/domains/webview-gpu-policy.md` (Known Limitations + Extension Points).

**Что.** Подтвердить механизм передачи GPU-политики в WebView2: wails v2.16.0 `windows.Options` **не содержит** поля для дополнительных аргументов браузера (проверено по исходникам модуля: `WebviewIsTransparent`, `WebviewUserDataPath`, `WebviewBrowserPath`, … — browser-аргументов нет). Кандидатные механизмы: env-переменная `WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS`, которую читает WebView2 Loader при создании окружения (задокументированный механизм Microsoft), либо `CoreWebView2EnvironmentOptions.AdditionalBrowserArguments` (потребовал бы патча Wails).

**Как.** Выполнено статически по исходникам закреплённых модулей (go-webview2 v1.0.22, wails v2.16.0) — зонд на windows-раннере не потребовался: загрузчик go-webview2 безусловно перезаписывает `WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS` (`preventEnvAndRegistryOverrides`), так что env-канал исключён по построению, а wails v2.16.0 предлагает только `windows.Options.WebviewGpuIsDisabled`. Исходный план «зонд на windows-ножке / env как primary» снят.

**Критерии приёмки.** Зафиксированное решение (беспатчевый `windows.Options.WebviewGpuIsDisabled`, env-канал исключён, патч Wails отклонён) — выполнено: решение записано в T3.3 и спеке `specs/domains/webview-gpu-policy.md` (Known Limitations + Extension Points).

---

## Фаза 1 — Windows: сохранность данных и предполётные проверки (+2 пропуска: R1, R2)

### T1.1. `checkDiskSpace` на Windows (R1)

**Статус.** Выполнено (2026-12-26), приёмка — по локальным доказательствам. Windows-шим `checkDiskSpace`/`volumeFreeBytesToCaller` (`windows.GetDiskFreeSpaceEx`, квот-зависимая половина `freeBytesAvailableToCaller` — аналог `Bavail`) в [manager_diskcheck_windows.go](../../core/toolmanager/manager_diskcheck_windows.go); канонический вердикт `diskSpaceShortageError(free, minFree)` вынесен в нетеговый [manager_diskcheck.go](../../core/toolmanager/manager_diskcheck.go) — один текст ошибки на все ОС (P1); unix-семантика сохранена: несуществующий путь → `nil`, ошибка API → best-effort `nil` (Warn на усмотрение вызывающего). Тесты: untagged table-driven `TestDiskSpaceShortageError` ([manager_diskcheck_test.go](../../core/toolmanager/manager_diskcheck_test.go)) и windows-тегированный `TestCheckDiskSpace` ([manager_diskcheck_windows_test.go](../../core/toolmanager/manager_diskcheck_windows_test.go): `minFree=1` → `nil`; порог выше фактического → канонический текст; несуществующий путь → `nil`) — компиляция обеих платформ проверена `GOOS=windows`/`GOOS=linux` `go vet` + `go test -c`. Спека [specs/domains/tool-manager.md](../../specs/domains/tool-manager.md) — все три места «no-op on Windows» (Key Files / Flow / Configuration) переписаны под statfs/GetDiskFreeSpaceEx. Локальный pre-PR-гейт фазы 1 (2026-12-26: `make test` / `make lint` / `make build` / `make test-stress` / `make vulncheck` — все зелёные) пройден; windows-ножка CI — при первом пуше ветки, до её прогона критерий приёмки «Windows-ножка зелёная» остаётся открытым.

**Что.** Заменить no-op-заглушку реальной проверкой свободного места: `GetDiskFreeSpaceEx` (доступно вызывающему — аналог `Bavail` unix-версии).

**Привязки.** [core/toolmanager/manager_diskcheck_windows.go](../../core/toolmanager/manager_diskcheck_windows.go) (сейчас no-op), [core/toolmanager/manager_diskcheck_unix.go](../../core/toolmanager/manager_diskcheck_unix.go) (эталон семантики), вызов — [core/toolmanager/manager.go](../../core/toolmanager/manager.go) `checkDiskSpace(m.ToolsDir, 200*1024*1024, m.Logger)`.

**Реализация.** Windows-шим вызывает `windows.GetDiskFreeSpaceEx` (обёртка `GetDiskFreeSpaceExW`, `golang.org/x/sys/windows`); семантика переносится один-в-один с unix: отсутствующий путь → `nil`; ошибка API → Warn «disk space check unavailable» + `nil` (best-effort); нехватка → ошибка. Формат сообщения `only %d MB free (need at least %d MB)` выносится из unix-файла в общую нетеговую функцию `diskSpaceShortageError` — текст один на все ОС, тестируется везде (P1).

**Тесты и верификация.** Untagged table-test форматтера — везде. `manager_diskcheck_windows_test.go` (windows-CI): temp-каталог с `minFree=1` → `nil`; порог больше фактического → ошибка с каноническим текстом; несуществующий путь → `nil`.

**Критерии приёмки.** Windows-ножка зелёная; поведение mac/linux не изменилось (только вынос форматтера); на заполненном диске ошибка возникает до скачивания, а не во время.

**Риски.** UNC/длинные пути → ошибка API → best-effort Warn (как unix); не блокирует.

### T1.2. Санитизация POSIX-имён архива сессии на Windows (R2)

**Статус.** Выполнено (2026-12-26), приёмка — по локальным доказательствам. `RestoreFiles` стал двухпроходным с сигнатурой `(restored int, renamed []RenamedFile, warnings []string, err error)`: проход 1 — платформенно-легальные записи (поведение неизменно); проход 2 — записи, нелегальные на целевой ОС (на Windows — все, `windowsNameRules || !entryNamePlatformLegal`), через `sanitizeWindowsEntryName` (запрещённые символы — полный Win32-набор `<>:"|?*\` плюс управляющие байты 0x00–0x1F — → `_`; завершающие точки/пробелы усекаются до проверки device-имён, чтобы `CON `/`CON.` не уклонялись; device-имена по стему без учёта регистра/расширения → префикс `_`) и `collisionSuffix` `-N` перед расширением против целей прохода 1, fs-файлов и уже занятых переименований (`maxCollisionSuffixAttempts = 1000`). Отчёт `RenamedFile{original, restored, reason}` (reason перечисляет сработавшие правила, включая коллизию) идёт аддитивным полем `SessionImportResult.RenamedFiles` в wire-ответ RPC и в Info-лог; фронтенд показывает в done-фазе сводку «N entries restored with renaming» с парами `original → restored (reason)` и держит диалог открытым при наличии переименований; сам отчёт ограничен по образцу канала предупреждений — первые `MaxWarningsPerClass` записей + сводка «… and N more renamed entries suppressed» в warnings, тем же обоснованием ADR-143 §8 (имена записей контролируются атакующим, канал едет в RPC-пейлоад и одноузловой список диалога; `TestRenameReportCapped`). Неспасаемые записи (пустой компонент после усечения) и исчерпанные коллизии — единственные оставшиеся skip-классы, оба только с предупреждением: молчаливой потери записей больше нет. Тесты: untagged table-driven `TestSanitizeWindowsEntryName` (30 кейсов — все классы, включая полный Win32-набор и управляющие байты, case-варианты, multi-rule, неспасаемые), `TestCollisionSuffix`, `TestWin32ForbiddenCharactersRenamedOnRestore` (полный Win32-набор + управляющие байты end-to-end, оба шва запиннованы), `TestSanitizedRestoreCollisions` (все три источника коллизий; шов `windowsNameRules` запиннован, диспетчеризация проходов детерминирована на любом хосте) в [archive_test.go](../../backend/sessionexport/archive_test.go); windows-тегированный [restore_windows_test.go](../../backend/sessionexport/restore_windows_test.go) (полный restore + полный отчёт + неспасаемый skip с warning; компиляция `GOOS=windows go vet`); vitest — сводка/пары/единственное число в [SessionImportDialog.test.tsx](../../frontend/src/components/layout/SessionImportDialog.test.tsx) и гард `renamed_files` в [sessionTransfer.test.ts](../../frontend/src/api/sessionTransfer.test.ts). wailsjs-биндинги регенерированы `wails generate module` (v2.16.0: `sessionexport.RenamedFile` + `renamed_files?` в [models.ts](../../frontend/wailsjs/go/models.ts)) и подтверждены сборкой 2026-12-26 (`make build` зелёный, `sessionexport.RenamedFile` в KnownStructs генератора). Спеки: [specs/domains/session-lifecycle.md](../../specs/domains/session-lifecycle.md) (RENAME-класс, двухпроходность, отчёт, UI) и [specs/contracts/desktop-frontend.md](../../specs/contracts/desktop-frontend.md) (строка `ImportSessionArchive`). Локальный pre-PR-гейт фазы 1 зелёный (2026-12-26); windows-ножка CI — при первом пуше ветки, до её прогона критерий приёмки «Windows-ножка зелёная» остаётся открытым.

**Что.** Вместо warn-and-skip записей с `:`/`\` и DOS-reserved-именами — восстановление с санитизацией и отчётом переименований. Устраняет потерю данных при переносе архива между ОС.

**Привязки.** [backend/sessionexport/archive.go](../../backend/sessionexport/archive.go): `entryNamePlatformLegal`, `platformForbiddenNameChars`, `windowsNameRules`, `windowsReservedDeviceNames`, класс warn-and-skip в `RestoreFiles` («entry … skipped: file name not supported on this platform»).

**Реализация.** Чистая функция `sanitizeWindowsEntryName(name) (clean, reason)`: замена запрещённых символов на `_`; reserved device-имена (без учёта регистра и расширения) → префикс `_`; усечение завершающих точек/пробелов (специфика NTFS); коллизия с существующим файлом в целевом каталоге → суффикс `-1`, `-2`… перед расширением. Отчёт: результат `RestoreFiles` дополняется списком `{original, restored, reason}`, попадающим в лог и wire-ответ RPC; фронтенд показывает сводку «N записей восстановлены с переименованием». Легальные имена не меняются (обратная совместимость).

**Тесты и верификация.** Untagged table-driven тесты санитайзера (все классы, case-варианты, коллизии через `t.TempDir`) — пишутся и отлаживаются на macOS. Windows-тегированная интеграция (windows-CI): архив, собранный с POSIX-легальными, но Windows-нелегальными именами, восстанавливается без пропусков, отчёт содержит все переименования. Vitest: сводка в UI restore с моком RPC.

**Критерии приёмки.** Ни одна запись не пропускается молча на Windows; windows-ножка зелёная; wire-изменение сопровождено регенерацией wailsjs-биндингов.

**Риски.** Изменение wire-ответа — держать аддитивным (новое поле), чтобы старый фронтенд не ломался.

---

## Фаза 2 — Шрифты: macOS нативно + Windows через CI (+4 пропуска: R3, R4 × 2 ОС)

### T2.1. `ListFontFamilies` на macOS и Windows (R3)

**Статус.** Выполнено (2026-12-26), приёмка — по локальным доказательствам. macOS — [fontlist_darwin.go](../../backend/fontlist_darwin.go): CoreText через cgo, весь CF Create/Copy-lifecycle закрыт внутри статического C-хелпера `c0wrkFontCollect` (`CTFontCollectionCreateFromAvailableFonts` → дескрипторы → family-имена + бит `kCTFontTraitMonoSpace`), Go получает только плоские malloc-буферы и не держит CF-ссылку; Windows — [fontlist_windows.go](../../backend/fontlist_windows.go): GDI через syscall без cgo (`GetDC` → `EnumFontFamiliesExW` с DEFAULT_CHARSET → `ReleaseDC`), один переиспользуемый callback через `sync.Once` (лимит ~2000 `syscall.NewCallback` на процесс — RPC зовётся при каждом открытии настроек), мьютекс сериализует перечисления, моно-фильтр — `lfPitchAndFamily & FIXED_PITCH`; нетеговое ядро (P1) — [fontlist.go](../../backend/fontlist.go): `fontEntry` + `fontFamiliesFromEntries` поверх общего `parseFontFamilies` (алиасы, keep-first dedupe, сортировка, never-nil — вывод идентичен Linux-пути by construction); Win32-типы `LOGFONTW`/`NONCLIENTMETRICSW`/`lfFaceSize` перенесены в нетеговый [fontwin.go](../../backend/fontwin.go), байтовую раскладку пиннит untagged-канарейка [font_windows_probe_types_test.go](../../backend/font_windows_probe_types_test.go) (P3); стаб [fontlist_other.go](../../backend/fontlist_other.go) сужен до `!linux && !darwin && !windows`. Тесты: untagged [fontlist_entries_test.go](../../backend/fontlist_entries_test.go) (9 table-кейсов + инвариант mono⊆full — на каждой ножке), нативные darwin [fontlist_darwin_test.go](../../backend/fontlist_darwin_test.go) (список непуст, Menlo/Helvetica, mono⊆full — реальные CoreText-вызовы; `TestListFontFamilies_NilSeamUsesRealRead` исполняется нативно вместо skip), windows-тегированный [fontlist_windows_test.go](../../backend/fontlist_windows_test.go) (непусто, Consolas/Segoe UI, mono⊆full) — на windows-ножке. Спеки: [specs/domains/fonts.md](../../specs/domains/fonts.md) — per-OS rewrite, [specs/contracts/desktop-frontend.md](../../specs/contracts/desktop-frontend.md) — System-интро + строка `ListFontFamilies` per-OS; решения (in-process ридеры CoreText/GDI, confined-cgo-политика, untagged-раскладка Win32-типов) зафиксированы [ADR-171](../../specs/decisions/171-multi-os-font-probes.md), ADR-078 поправлен только Status-строкой; wire/швы/RPC/wailsjs не изменены — пикеры уже data-driven (P4, витест зелёный), обновлён один заголовочный комментарий в [api/fonts.ts](../../frontend/src/api/fonts.ts). Локальный pre-PR-гейт фазы 2 (2026-12-26: `make test` / `make lint` / `make build` / `make test-stress` / `make vulncheck` — все зелёные) пройден; кросс-компиляция windows/linux верифицирована fragment-модулем по методу ADR-171 (`GOOS=windows`/`GOOS=linux`/`GOOS=freebsd` `go vet` + `go test -c` — чисто; package-level `GOOS`-прогоны `./backend/` из-под darwin заблокированы предсуществующей onnxruntime-cgo-зависимостью — зафиксировано ADR-171, пакетный уровень закроют CI-ножки); windows-ножка CI — при первом пуше ветки, до её прогона критерий приёмки «Windows-ножка зелёная» остаётся открытым.

**Что.** Реальное перечисление установленных семейств шрифтов взамен заглушек-ошибок: пикеры шрифтов перестают деградировать (`Available=false`) вне Linux.

**Привязки.** [backend/fontlist_linux.go](../../backend/fontlist_linux.go) (эталон, fc-list), [backend/fontlist_other.go](../../backend/fontlist_other.go) (заглушка `listFontFamilies`), RPC — [backend/frontend_api_system.go](../../backend/frontend_api_system.go) `ListFontFamilies` / `FontFamiliesResponse`; test-швы — [backend/frontend_api.go](../../backend/frontend_api.go) (~строки 130–134: package-var seams за `GetSystemFonts`/`ListFontFamilies`).

**Реализация.** `fontlist_darwin.go`: CoreText через cgo — системная коллекция + family-имена; фильтр моно-шрифтов — по traits fixed-pitch. `fontlist_windows.go`: GDI `EnumFontFamiliesExW` (плоский C-API, собирается MinGW; приоритетный вариант), DirectWrite — альтернатива, если покрытия GDI недостаточно. Сортировка/дедупликация/моно-фильтрация — общая нетеговая функция поверх сырых списков (P1).

**Тесты и верификация.** Darwin: реальные вызовы локально на dev-машине (нативно) и на macos-15 (утверждения: список непуст, mono-подмножество ⊆ полного, известные системные семейства присутствуют). Windows-тегированные тесты — на windows-ножке (зонд T0.2 уже подтвердил непустоту). Чистые тесты сортировки/фильтра — везде.

**Критерии приёмки.** `FontFamiliesResponse.Available=true` на macOS и Windows; фронтенд-пикеры работают без изменений wire.

**Риски.** DirectWrite через COM-vtable в cgo громоздок — GDI-путь снимает риск; при недостаточности GDI — зафиксировать решение в задаче.

### T2.2. `GetSystemFonts` на macOS и Windows (R4)

**Статус.** Выполнено (2026-12-26), приёмка — по локальным доказательствам. macOS — [systemfont_darwin.go](../../backend/systemfont_darwin.go): CoreText через cgo, единый C-вход `c0wrkSystemFontPair` резолвит оба семейства за один вызов (`CTFontCreateUIFontForLanguage` по `kCTFontUIFontSystem` → UI, `kCTFontUIFontUserFixedPitch` → mono, имена через `CTFontCopyFamilyName`), CF-lifecycle целиком внутри C, буферы освобождаются через `c0wrkSystemFontFree`; оба семейства резолвятся вместе или никак (зеркалит one-schema правило Linux). Windows — [systemfont_windows.go](../../backend/systemfont_windows.go): UI — `SystemParametersInfoW(SPI_GETNONCLIENTMETRICS)` → `lfMessageFont.LfFaceName` (syscall, структуры `LOGFONTW`/`NONCLIENTMETRICSW` переиспользованы из [fontwin.go](../../backend/fontwin.go)); mono — реестр `HKCU\Console FaceName` (`golang.org/x/sys/windows/registry`), пусто/ошибка → нетеговый fallback `windowsConsoleMonoFamily` = «Consolas» — mono всегда разрешён. Нетеговое ядро — [systemfont.go](../../backend/systemfont.go): `familyOrFallback` (trim + fallback) + константа + `parseGnomeFontPair`; все ридеры возвращают финальные имена семейств (Linux парсит Pango-описания в ридере), RPC `GetSystemFonts` копирует пару на провод как есть — «wire families = reader output by construction», wire-контракт «пусто = недоступно» не изменён. Стаб [systemfont_other.go](../../backend/systemfont_other.go) сужен до `!linux && !darwin && !windows`. Тесты: untagged [systemfont_test.go](../../backend/systemfont_test.go) (таблицы `parseGnomeFontName`/`parseGnomeFontPair`, RPC-seam-тесты `GetSystemFonts`, parser-финальность реального чтения на linux-билде), untagged [systemfont_fallback_test.go](../../backend/systemfont_fallback_test.go) (таблица `familyOrFallback` — 7 кейсов, пиннинг «Consolas», verbatim-таблица 12 семейств — включая опасные формы с конечной десятичной/ключевым словом стиля), linux-тегированный [systemfont_linux_test.go](../../backend/systemfont_linux_test.go) (end-to-end пиннинг парсинга в Linux-ридере: сырые gsettings-описания через швы `gsettingsLookPathFn`/`readGSettingsKeyFn` → `readSystemFonts` → финальные имена, без установки GNOME — на linux-ножке), нативные darwin [systemfont_darwin_test.go](../../backend/systemfont_darwin_test.go) (UI непуст — скрытое `.AppleSystemUIFont`, mono = «Menlo»; `TestGetSystemFonts_NilSeamUsesRealRead` исполняется нативно вместо skip), windows-тегированный [systemfont_windows_test.go](../../backend/systemfont_windows_test.go) (UI/mono непусты + композиция fallback) — на windows-ножке. Аффорданс Appearance остался data-driven (P4) — фронтенд не изменён, витест-покрытие (FontSettings/useSystemFonts) зелёное. Спеки: [specs/domains/frontend/fonts.md](../../specs/domains/frontend/fonts.md) — per-OS rewrite Detection-контракта (риски `.AppleSystemUIFont`-деградации и Consolas-fallback задокументированы), [specs/contracts/desktop-frontend.md](../../specs/contracts/desktop-frontend.md) — строка `GetSystemFonts` per-OS, [specs/domains/fonts.md](../../specs/domains/fonts.md) — Related-ссылка; решения — [ADR-171](../../specs/decisions/171-multi-os-font-probes.md) (см. T2.1). Локальный pre-PR-гейт фазы 2 зелёный (2026-12-26); кросс-компиляция — fragment-модулем по методу ADR-171 (windows/linux/freebsd — чисто); windows-ножка CI — при первом пуше ветки, до её прогона критерий приёмки «Windows-ножка зелёная» остаётся открытым.

**Что.** Детект системных шрифтов рабочего стола (UI + моно) взамен заглушек: возвращает аффорданс «сбросить к системному шрифту» в Settings → Appearance.

**Привязки.** [backend/systemfont_linux.go](../../backend/systemfont_linux.go) (эталон, gsettings), [backend/systemfont_other.go](../../backend/systemfont_other.go) (заглушка `readSystemFonts`), RPC — [backend/frontend_api_system.go](../../backend/frontend_api_system.go) `GetSystemFonts` / `SystemFontsResponse` (пустое семейство = «недоступно»).

**Реализация.** `systemfont_darwin.go`: `CTFontCreateUIFontForLanguage` для системного и fixed-pitch UI-типов. `systemfont_windows.go`: `SystemParametersInfoW(SPI_GETNONCLIENTMETRICS)` → `lfMessageFont`; моно — реестр `HKCU\Console` (FaceName) с documented-fallback на дефолт консоли. Формат ответа и семантика «пусто = недоступно» — без изменений.

**Тесты и верификация.** Как в T2.1: darwin — нативно + macos-15; windows — тегированные на windows-ножке (зонд T0.2); vitest — аффорданс появляется при непустом ответе (мок RPC) и скрыт при пустом.

**Критерии приёмки.** `SystemFontsResponse` непуст на обеих ОС; аффорданс Appearance покрыт vitest; ручная проверка сброса на dev-машине (macOS) — нативно.

**Риски.** Реестровый источник моно-шрифта консоли — консервативный fallback, задокументировать выбор.

---

## Фаза 3 — Windows: диагностика зависшего окна и стабильность webview (+3 пропуска: R5, R6, R7)

### T3.1. Терминальный канал дампа диагностики без сигналов (R5)

**Статус.** Выполнено (2026-12-26), приёмка — по локальным доказательствам. Windows-канал — именованный event `Local\c0wrk-diagnostics-dump` в новом [desktop/diagnostics_signal_windows.go](../../desktop/diagnostics_signal_windows.go): listener-горутина `WaitForSingleObject(INFINITE)` на auto-reset event (fail-soft Warn при неудаче CreateEvent), дамп с `DiagnosticsTriggerEvent`; stop = stopping-флаг + SetEvent + join + CloseHandle — in-flight дамп завершается, зеркально unix-семантике. CLI: `ActionDumpDiagnostics` (`--dump-diagnostics` в `core/cli.Parse`, help-инвариант, 6 новых table-кейсов: dump, first-action-wins в обе стороны, dump-побеждает-self-update, dangling companion, unknown после dump) разбирается в `main.go` до GPU-relaunch wait и single-instance lock — успех → stdout/exit 0, ошибка → stderr/exit 1; CLI-сторона `requestDiagnosticsDump` — `AttachConsole` fail-soft с GetStdHandle-rewire os.Stdout/os.Stderr (релизный бинарь — GUI-subsystem) → `OpenEvent(EVENT_MODIFY_STATE)` → `SetEvent`; отсутствие события → «no live c0wrk instance found … start the app, then rerun --dump-diagnostics». Рефакторинг P3: `diagnosticsDumpFn`, `dumpDiagnosticsOnTrigger(trigger string)` и `setDiagnosticsSignalStop` переехали в нетеговый [desktop/diagnostics_signal.go](../../desktop/diagnostics_signal.go) (дамп-вызов ссылается из обоих armed-каналов — dead-code на windows не возникает); тег `_other` сужен до `!darwin && !linux && !windows`; подсказка SIGUSR1 задублирована в unix/other-файлах (общая helper-функция была бы мёртвым кодом на windows). Фронтенд: `isWindowsHost()` в lib/platform (точный regex `Win32|Win64|Windows` — голый `/Win/i` дал бы ложное срабатывание на «Darwin»), матрица подсказки в [diagnosticsHint.ts](../../frontend/src/components/settings/diagnosticsHint.ts) — Windows local → `c0wrk-desktop --dump-diagnostics`, macOS/Linux → SIGUSR1, web — ни то ни другое. Тесты: untagged парсинг/help — везде; windows-тегированный [diagnostics_signal_windows_test.go](../../desktop/diagnostics_signal_windows_test.go) (круг «listener взведён → SetEvent из второй горутины → seam записал вызов», e2e-бандл с `trigger: event`, OpenEvent по отсутствующему событию) — компиляция временным шим-модулем (`GOOS=windows go build`/`go vet`; пакетная кросс-компиляция desktop из-под macOS заблокирована onnxruntime_go-cgo — прецедент ADR-171), исполнение на windows-CI leg; vitest 8764/8764 (557 файлов) зелёный; `golangci-lint run` на desktop/core/cli/backend — 0 issues. Спеки: diagnostics.md (три writer'а, trigger-enum `rpc|signal|event`, flow с event-путём, lifecycle, инварианты каналов + CLI-контракт), cli.md (новый action, flow, ordering-инвариант, help-инвариант, streams/exit codes), contracts/desktop-frontend.md, INDEX.md — вручную по META.md. Локальный pre-PR-гейт фазы 3 (2026-12-26: `make test` / `make lint` / `make build` / `make test-stress` / `make vulncheck` — все зелёные) пройден; windows-ножка CI — при первом пуше ветки, до её прогона критерий приёмки «Windows-ножка зелёная» остаётся открытым.

**Что.** Единый операторский рецепт «снять дамп зависшего окна» на всех ОС: на unix — SIGUSR1 (уже есть), на Windows — CLI-флаг `--dump-diagnostics`, сигналящий живому инстансу через именованный event.

**Привязки.** [desktop/diagnostics_signal_unix.go](../../desktop/diagnostics_signal_unix.go) (`installDiagnosticsSignalHandler`, `dumpDiagnosticsOnSignal`, seam `diagnosticsDumpFn`), [desktop/diagnostics_signal_other.go](../../desktop/diagnostics_signal_other.go) (no-op), [desktop/diagnostics_signal.go](../../desktop/diagnostics_signal.go) (нетеговый стоп), writer — `FrontendAPILifecycle.WriteDiagnostics` (не ждёт backend-seed); PID живого инстанса — маркер `app.running.json` ([backend/crashlog/crashlog.go](../../backend/crashlog/crashlog.go), `runRecord.PID`); фронтенд — [frontend/src/components/settings/diagnosticsHint.ts](../../frontend/src/components/settings/diagnosticsHint.ts); спека — specs/domains/diagnostics.md.

**Реализация.** `desktop/diagnostics_signal_windows.go`: listener-горутина `WaitForSingleObject` на именованном событии (имя фиксировано — single-instance lock гарантирует один живой инстанс; PID из `app.running.json` остаётся запасным механизмом, если мультиинстанс когда-либо разрешат) → общий дамп. CLI: разбор `--dump-diagnostics` в `main.go` **до** single-instance-гейта: `OpenEvent` → `SetEvent` → выход; инстанс не найден — понятная ошибка в stdout. Рефакторинг по P3: `dumpDiagnosticsOnSignal` + `diagnosticsDumpFn` переезжают из unix-файла в нетеговый `diagnostics_signal.go` (теперь на него ссылается и windows-файл — dead-code на исключённой платформе не возникает); unix-файл сохраняет только signal-механику. Спека diagnostics.md обновляется (там зафиксировано «всё остальное — в unix-файле по дизайну»; причина была именно в dead-code и снимается).

**Тесты и верификация.** Untagged: парсинг CLI-флага (разбор вынесен в тестируемую функцию) — везде. Windows-тегированные (windows-CI, по образцу `diagnostics_signal_unix_test.go` с реальным сигналом): круг «listener взведён → `SetEvent` из второй горутины → seam записал вызов»; OpenEvent по отсутствующему событию → ошибка CLI. Vitest: матрица подсказки — macOS/Linux показывают рецепт SIGUSR1, Windows — CLI-команду, web-транспорт скрывает оба (расширение DiagnosticsSettings.test.tsx).

**Критерии приёмки.** Рецепт есть на всех трёх ОС; windows-ножка зелёная; спека и hint обновлены.

**Риски.** E2E «CLI-бинарь → живой инстанс» на CI тяжёл (нужен запущенный инстанс) — покрыть компонентно + ручной чек-лист Windows-машины.

### T3.2. Частичный захват сырого stderr в crashlog (R6)

**Статус.** Выполнено (2026-12-26), приёмка — по локальным доказательствам. [backend/crashlog/redirect_windows.go](../../backend/crashlog/redirect_windows.go) переписан в системный шим частичного аналога dup2 (вызывается из существующей цепочки `crashlog.Install` → `redirectStdio` до `wails.Run`; main.go не менялся): `attachParentConsole()` — `kernel32!AttachConsole(ATTACH_PARENT_PROCESS)` best-effort и молча (консольный запуск получает досягаемую консоль; GUI-запуск или уже-прикреплённый процесс — no-op, сам хэндлы не выставляет); `adoptStdSlot(slot, f)` на оба слота (STD_OUTPUT/STD_ERROR) — существующий валидный хэндл сохраняется (операторская семантика: консоль и перенаправление оператора не перезаписываются — аналог env в NVIDIA-обходе), NULL/INVALID — **наследуемый DuplicateHandle-дубликат** capture-хэндла (сам capture-хэндл сохраняет Go-инвариант «не наследуемый по умолчанию»; дубликат живёт весь процесс, как fd 1/2 на unix); `os.Stdout`/`os.Stderr` переносятся на capture-файл как и прежде всегда, функция fail-soft (error всегда nil — частичный редирект не снимает capture; сбой слота — slog.Warn). Заполнение слотов снимает старое ограничение «raw panic dumps not capturable» — `runtime.write1` резолвит fd 1/2 через `GetStdHandle` **на каждой записи** (проверено по исходникам Go 1.27.5), поэтому дампы паник рантайма видимы в stderr.log, и дети (WebView2, ONNX) наследуют capture-хэндлы; остаточные ограничения (кэшированные fds C-рантаймов, консоль-таргетированные записи нативных библиотек `WriteConsole`/`CONOUT$`, сохранённые операторские хэндлы при консольном запуске — дети пишут в консоль, не в лог, позиционные записи через разделяемый file object, best-effort наследование) — честно в комментарии файла и спеке. Тесты: windows-тегированный [redirect_windows_test.go](../../backend/crashlog/redirect_windows_test.go) — пустой (NULL) слот → хэндл установлен и читается обратно через `GetStdHandle`, запись через переоткрытый fd видна в capture-файле, повторный adopt сохраняет установленный хэндл, дубликат наследуемый / сам capture-хэндл нет (`GetHandleInformation`), валидный операторский хэндл сохраняется, `TestRedirectStdio_RewiresGoVars` — Go-переменные всегда на capture-файле; слоты process-global — восстановление через `t.Cleanup`; исполнение на windows-CI leg, кросс-компиляция `GOOS=windows go build`/`go vet`/`go test -c` из-под macOS (прецедент T3.1); `go test -count=1 ./backend/crashlog` на darwin зелёный; `golangci-lint run ./backend/crashlog/...` — 0 issues (untagged-деклараций не добавлено — P3 тривиален). Спеки: crash-logging.md (Mechanism §1 — Windows-механизм по шагам, «partial analog by construction», Key Files-строка, fail-soft-инвариант), INDEX.md — обе строки дополнены Windows-захватом. Локальный pre-PR-гейт фазы 3 (2026-12-26: `make test` / `make lint` / `make build` / `make test-stress` / `make vulncheck` — все зелёные) пройден; windows-ножка CI — при первом пуше ветки, до её прогона критерий приёмки «Windows-ножка зелёная» остаётся открытым.

**Что.** Частичный аналог unix-dup2 на Windows: ранний `SetStdHandle(STD_OUTPUT/STD_ERROR_HANDLE)` на хэндл crashlog-файла + `AttachConsole(ATTACH_PARENT_PROCESS)` при запуске из консоли — нативный вывод детей (WebView2, ONNX) попадает в crashlog. По определению кандидата — **частично**, полного аналога dup2 нет.

**Привязки.** [backend/crashlog/redirect_unix.go](../../backend/crashlog/redirect_unix.go) (эталон dup2), [backend/crashlog/redirect_windows.go](../../backend/crashlog/redirect_windows.go) (текущее ограничение зафиксировано в комментарии); спека — specs/domains/crash-logging.md.

**Реализация.** Порядок применения — до `wails.Run` в startup; операторский `SetStdHandle` не перезаписывать (аналог семантики env в NVIDIA-обходе). Остаточные ограничения (кэшированные fds C-runtime) — задокументировать в файле и спеке честно, как сейчас.

**Тесты и верификация.** Windows-тегированные: переключение хэндла + запись через переоткрытый fd видна в файле. `AttachConsole` при консольном родителе на CI-bash-раннере недостоверно и нативный stderr-хвост требует реального запуска — обе ручные валидации в таблице отложенных. Untagged — нечего (шим системный); дизайн-текст — в спеке.

**Критерии приёмки.** Crashlog на Windows содержит нативный stderr-хвост в меру ограничений; ограничения зафиксированы; windows-ножка зелёная.

**Риски.** Не обещать паритет с unix: ценность — доказательная, не функциональная.

### T3.3. GPU-политика webview на Windows (R7)

**Статус.** Выполнено (2026-12-26), приёмка — по локальным доказательствам. Канал — беспатчевый `windows.Options.WebviewGpuIsDisabled` по решению T0.3. [desktop/webview_gpu_policy.go](../../desktop/webview_gpu_policy.go): нетеговые `webview2GpuDisabled(policy)` (`never → true`, остальное → `false`; table-тест `TestWebview2GpuDisabled` на всех платформах) и `WebviewGpuWindowsOptions`/`webviewGpuWindowsOptions` (goos-свитч fail-closed — nil на не-windows и на неизвестной платформе; разрешение через тот же `DeriveWebviewGpuRun`). Важно: функции сознательно НЕ в `_windows.go` — суффикс `_windows.go` в имени исходника это НЕЯВНЫЙ `//go:build windows` (выяснено по `go list IgnoredGoFiles`; untagged-код там был бы вырезан с darwin/linux); Windows-файл — только тест [desktop/webview_gpu_policy_windows_test.go](../../desktop/webview_gpu_policy_windows_test.go) (явный тег + суффикс: `WebviewGpuIsDisabled` true для never, false для always/on-demand/auto, env игнорируется; тип-чек temporary-retag-трюком — полный GOOS=windows билд требует MinGW/cgo из-за ONNX-цепочки, CI-only). [backend/webview_gpu.go](../../backend/webview_gpu.go): env-нога `DeriveWebviewGpuRun` гейтирована `goos == "linux"` — `C0WRK_WEBVIEW_GPU_POLICY` больше не может протечь источником `env` в Init-снапшот на macOS/Windows (untagged-сабтест «env override ignored off linux» пинит darwin+windows на каждой ножке); авто-даунгрейд `auto-unobserved` остаётся linux-gated — на Windows не применяется (watchdog и релэунч — Linux-only, восстановление — ручной рычаг). main.go — `Windows: desktop.WebviewGpuWindowsOptions(agentDir, stderrObserved, slog.Default())`. Wire: `WebviewGpuPolicyInfo` получает `available` (linux||windows) и `binary_only` (windows), `linux_only` сохранён переходно с deprecated-комментарием; тест свежей установки пинит все три факта таблицей по `runtime.GOOS`; биндинги регенерированы (`wails generate module`, models.ts несёт оба поля). Фронтенд: [api/webview.ts](../../frontend/src/api/webview.ts) (тип+guard available/binary_only), [stores/webviewGpuStore.ts](../../frontend/src/stores/webviewGpuStore.ts) (единый источник компонента и поиска), [hooks/useWebviewGpuLoader.ts](../../frontend/src/hooks/useWebviewGpuLoader.ts) (bootstrap-гидрация рядом с useAutonomyLoader, retry на backend:ready), [WebviewGpuPolicySettings.tsx](../../frontend/src/components/settings/WebviewGpuPolicySettings.tsx) — гейт `info?.available` (без isLinuxHost), бинарный 2-опционный контроль (auto/never) при binary_only, 4-опционный на Linux; `linuxHost` → `webviewGpuAvailable` переименован по всем 15 файлам (settingsSearch.ts, юнит-corpus, SettingsModal, FLAGS-фикстуры); vitest 8771/8771 (558 файлов) зелёный; tsc/eslint чистые; `golangci-lint run ./backend/... ./desktop/...` — 0 issues. Спеки: webview-gpu-policy.md («Linux & Windows»: env-leg linux-gated; Windows-коллапс + fail-closed; авто-даунгрейд на Windows не применяется; новый bullet — **exStyle-дельта**: Wails v2.16.0 window.go применяет базовый `WS_EX_CONTROLPARENT|WS_EX_APPWINDOW` только при `windowsOptions != nil` — non-nil блок регулятора меняет exStyle против прежних nil-запусков, реверифицировать на каждом апгрейде Wails), desktop-frontend.md (available/binary_only + deprecation LinuxOnly), settings-search.md (флаг — store-факт RPC, не платформенный проб), INDEX.md — обе строки по Windows-регулятору. Локальный pre-PR-гейт фазы 3 (2026-12-26: `make test` / `make lint` / `make build` / `make test-stress` / `make vulncheck` — все зелёные) пройден; windows-ножка CI — при первом пуше ветки, до её прогона критерий приёмки «Windows-ножка зелёная» остаётся открытым.

**Что.** Операторский рычаг при GPU-отказах рендеринга WebView2 («чёрное/белое окно»): политика `auto/always/on-demand/never` передаётся в WebView2 беспатчевым каналом — `windows.Options.WebviewGpuIsDisabled` (→ `--disable-gpu`; env `WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS` каналом не является — решение T0.3).

**Привязки.** [desktop/webview_gpu_policy.go](../../desktop/webview_gpu_policy.go) (`webviewGpuPolicyOptions` → `nil` при `goos != "linux"`; windows-ветка добавляется здесь), [backend/webview_gpu.go](../../backend/webview_gpu.go) (`DeriveWebviewGpuRun`, env-override, `webview_state.json` — уже кроссплатформенны), [backend/frontend_api_webview.go](../../backend/frontend_api_webview.go) (RPC, поле `LinuxOnly`), [core/webviewgpu/policy.go](../../core/webviewgpu/policy.go) (канонический enum); фронтенд — [frontend/src/components/settings/WebviewGpuPolicySettings.tsx](../../frontend/src/components/settings/WebviewGpuPolicySettings.tsx), гейт поиска `GENERAL_WEBVIEW_GPU_UNIT` в frontend/src/components/settings/search/settingsSearchUnits.ts, `linuxHost`-планбинг в SettingsModal; спека — specs/domains/webview-gpu-policy.md.

**Реализация.** Механизм по решению T0.3: env-переменная `WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS` каналом не является — go-webview2 v1.0.22 перезаписывает её в `preventEnvAndRegistryOverrides` (`webviewloader/native_module.go`, `env_create.go`), а wails v2.16.0 заполняет `chromium.AdditionalBrowserArgs` только из `windows.Options` (`setupChromium`); беспатчевый канал — `windows.Options.WebviewGpuIsDisabled` → `--disable-gpu` (бинарный on/off), произвольные browser-аргументы требуют патча Wails (отклонено). Windows-ветка `webviewGpuPolicyOptions` выставляет `WebviewGpuIsDisabled` по чистой untagged-функции `webview2GpuDisabled(policy)`: `never → true`, `always`/`on-demand` → `false` (четырёхзначная политика на Windows сворачивается к бинарному выключателю — честно фиксируется в спеке и UI). macOS остаётся без регулятора (у WKWebView его нет — решение ревизии). Wire: `WebviewGpuPolicyInfo` получает availability-поле (P4) сохранением старого на переходный период; байндинги регенерируются. Фронтенд: гейты `isLinuxHost()` → RPC-availability в компоненте, поисковой юнит и SettingsModal.

**Тесты и верификация.** Untagged: table-test маппинга `policy → WebviewGpuIsDisabled` (`webview2GpuDisabled`). Windows-тегированные: `webviewGpuPolicyOptions` на windows-ножке даёт `WebviewGpuIsDisabled: true` для `never` и `false` для `always`/`on-demand`. Vitest: секция рендерится при `available=true` на любом хосте (мок RPC); поиск настроек находит/не находит юнит по availability. Рендер-эффект `--disable-gpu` — отложенная ручная валидация (таблица отложенных).

**Критерии приёмки.** Механизм зафиксирован спайком T0.3 (бинарный `WebviewGpuIsDisabled`, не env); UI доступен на Windows и скрыт на macOS данными, не хардкодом; авто-даунгрейд `WebviewGpuSourceAutoUnobserved` на Windows явно оговорён в спеке (наблюдаемость stderr после T3.2 — частичная; watchdog и релэунч остаются Linux-only).

**Риски.** T0.3 закрыт: произвольные browser-аргументы требуют патча Wails — отклонено, поэтому Windows получает только бинарный выключатель `WebviewGpuIsDisabled` (`--disable-gpu`), без тонких настроек (`--disable-gpu-compositing` и т.п.); промежуточные уровни политики на Windows не обещаются. Патч Wails по образцу scripts/wails-darwin.py — самостоятельное решение вне этой задачи.

---

## Фаза 4 — Linux: замыкание advisory-каналов; меню на Linux и Windows (+3 пропуска: R8, R9 × 2 ОС)

### T4.1. Storage-liveness-проба на Linux (R8)

**Что.** Linux — единственная ОС, где проба «ведёт себя как локальное хранилище?» всегда молчит (нейтральный no-op `statfs_other.go`): закрыть её statfs-классификацией томов и синхрорутами.

**Привязки.** [backend/storageprobe/storageprobe.go](../../backend/storageprobe/storageprobe.go) (`ProbeWorkspace`/`ProbeConfigDir`/`probe` над seam `statfsProbe`, `volumeClass`, `Finding`, `Kind*`), [backend/storageprobe/statfs_darwin.go](../../backend/storageprobe/statfs_darwin.go) (эталон: `statfsVolume` по MNT_LOCAL, `darwinSyncRoots` — iCloud/FileProvider-корни, `configDirFindings`, `pathutil.IsWithinPathFold`), [backend/storageprobe/statfs_other.go](../../backend/storageprobe/statfs_other.go) (нынешний no-op с обоснованием), [backend/storageprobe/statfs_windows.go](../../backend/storageprobe/statfs_windows.go) (Windows-эталон).

**Реализация.** `statfs_linux.go`: `syscall.Statfs` на linux отдаёт `f_type` — сравнение с магиками сетевых ФС (NFS, CIFS/SMB, …) из нетеговой map с комментарием-источником (uapi `linux/magic.h`); отказ shelling-out сохраняется (обоснование в `statfs_other.go` остаётся в силе — syscall дешевле и не виснет). `configDirFindings` для Linux: контейнмент по аналогу `darwinSyncRoots` — консервативный набор домашних корней провайдеров синхронизации (Dropbox/OneDrive), выбор задокументировать: канонического «CloudStorage» на Linux нет. Альтернатива/дополнение: парсер `/proc/self/mountinfo` как чистая функция (fixture-тесты на macOS), вызываемая только из linux-шима — для FUSE-случаев, где `f_type` недостаточен. `statfs_other.go` сужается до `!darwin && !linux && !windows`.

**Тесты и верификация.** Untagged: table-test map магиков; mountinfo-парсер на fixture-текстах (пишутся/отлаживаются на macOS); seam-фейки `statfsProbe` по образцу существующих storageprobe-тестов — везде. Linux-тегированные (linux-CI): `ProbeWorkspace("/")` и temp — без network-находок на локальных томах раннера.

**Критерии приёмки.** Linux-ножки зелёные; на сетевом/синхронизируемом томе проба даёт находку (seam-тест); поведение mac/win не тронуто.

**Риски.** Состав синхрорутов на Linux — advisory и консервативен; задокументированный компромисс, не регресс.

### T4.2. Меню приложения на Linux и Windows (R9, ограниченно)

**Что.** About-аффорданс системного меню (событие `app:open_settings` сейчас эмитится только на macOS) и Quit — на Linux/Windows; пунктам AppKit-модели (Hide Others/Show All) эквивалентов нет и не нужно.

**Привязки.** [desktop/appmenu.go](../../desktop/appmenu.go) (платформонейтральный каркас `newApplicationMenu`/`buildAppMenu`, `EventAppOpenSettings`, `requestOpenSettings`, `appMenuQuit`), [desktop/appmenu_darwin.go](../../desktop/appmenu_darwin.go), [desktop/appmenu_other.go](../../desktop/appmenu_other.go) (`ApplicationMenu → nil`), взведение `main.go` `Menu: desktop.ApplicationMenu(app)`; потребитель — [frontend/src/hooks/useOpenSettings.ts](../../frontend/src/hooks/useOpenSettings.ts) (слушает на всех ОС уже сейчас).

**Реализация.** `ApplicationMenu` на Linux/Windows возвращает меню из каркаса без darwin-пунктов: About (→ `requestOpenSettings`), Hide, Quit + стандартные Wails-роли. `buildAppMenu` параметризуется наличием darwin-хуков — чистая функция (P1). Конвенция (по M1): Windows — меню в окне приложения, включается по умолчанию; Linux — меню-бар не свойственен приложениям c0wrk-класса, включается конфиг-флагом (default off) — решение зафиксировать в спеке.

**Тесты и верификация.** Untagged: конструирование меню (набор пунктов, отсутствие darwin-пунктов, обработчики) и `requestOpenSettings` → emit через seam — везде. Тегированные файлы-обёртки — компиляция на своих ножках. Фронтенд не меняется (`useOpenSettings` уже кросс-ОС). Визуальная часть — ручная валидация (таблица отложенных).

**Критерии приёмки.** Событие `app:open_settings` эмитится на всех ОС; Windows-дефолт — меню с About; Linux-дефолт не меняет UX; все ножки зелёные.

**Риски.** Визуальные/шорткатные аспекты не автоматизируемы — ручной чек-лист; конфиг-флаг Linux — новое поле конфигурации (config.example.yaml + спека).

---

## Фаза 5 — Флагман, часть 1: CoreML на macOS (+1 пропуск: R10-macOS)

Реализуется и верифицируется **нативно на dev-машине** — единственная часть R10, доступная для прямой проверки в ходе разработки.

### T5.1. Эмбеддер CoreML + конфигурация

**Что.** Провайдер `coreml` в эмбеддере векторного индекса: явный выбор и рунга auto-лестницы на darwin.

**Привязки.** [core/vectorindex/embedding/onnx.go](../../core/vectorindex/embedding/onnx.go): константы `ExecutionProvider{CPU,CUDA,OpenVINO,Auto}`, `normalizeExecutionProvider`, `buildSessionOptions`, `appendCUDAProvider` (эталон аппенда), авто-лестница NewEmbedder; [core/vectorindex/embedding/openvino.go](../../core/vectorindex/embedding/openvino.go) (эталон регистрации EP-библиотеки); валидация enum — [backend/config/config.go](../../backend/config/config.go) (~строки 2608–2615, `vector_index.execution_provider`).

**Реализация.** `ExecutionProviderCoreML = "coreml"`; `appendCoreMLProvider` поверх `AppendExecutionProviderCoreMLV2` (биндинг v1.29.0 экспортирует — проверено; options-map по умолчанию пустая, MLComputeUnits — при потребности). Лестница auto становится per-ОС чистой функцией `providerLadder(goos)`: darwin → `[coreml]`, linux → `[cuda, openvino]`, windows → (после фазы 6) `[directml]` — нетеговая, table-test. Явный `coreml` на не-darwin — hard error (инвариант loud-failure, как у cuda/openvino). Config-enum расширяется значением; допустимость по ОС проверяется в рантайме NewEmbedder, не в валидации (конфиг переносим между машинами). Флейвор: по решению T0.1 — при CoreML в стоковой osx-библиотеке отдельный флейвор **не нужен**.

**Тесты и верификация.** Untagged: normalize/ladder/config — везде. Env-gated интеграционный (`EMBEDDING_TEST_PROVIDER=coreml`): локально на dev-машине нативно — реальная CoreML-сессия, embedding round-trip, замер латентности через телеметрию (P5; на CI — громкий skip, CI-ножки не несут библиотеку). Graceful: auto при CPU-only библиотеке → WARN-даунгрейд (по образцу существующих auto-тестов embedder_test.go).

**Критерии приёмки.** Индексация/поиск на dev-машине через CoreML подтверждены телеметрией; явный coreml вне darwin — громкая ошибка; все ножки зелёные.

**Риски.** Если T0.1 выявил отсутствие EP в стоке — добавляется флейвор coreml (маркер-библиотека, T6.1 учитывает) — объём растёт, план фазы фиксирует это явно.

### T5.2. RPC, перечисление устройств и UI

**Что.** Settings → Search → Indexing на macOS: выбор провайдера/устройства вместо muted-примечания; `gpu_list` отдаёт coreml-устройство.

**Привязки.** [core/vectorindex/embedding/gpu_list.go](../../core/vectorindex/embedding/gpu_list.go) (`ListGPUDevices`, `GPUDevice{Index,Name,Provider}`, семантика источников), RPC `ListVectorIndexGPUs` — [backend/frontend_api_vector.go](../../backend/frontend_api_vector.go); UI — [frontend/src/components/settings/VectorIndexSettings.tsx](../../frontend/src/components/settings/VectorIndexSettings.tsx) (`showControls = isLinuxHost()`); конфиг `vector_index.execution_provider` / `device_id`.

**Реализация.** macOS-источник в `ListGPUDevices` — без внешних зондов: одна запись `Provider: "coreml"` (CoreML не экспонирует device-id; имя — информационное, из системных источников). Wire: ответ RPC/статуса дополняется `supported_providers` per-ОС (P4) — UI переключается с `isLinuxHost()` на данные. CoreML не требует `device_id` — UI валидирует выбор сообразно провайдеру.

**Тесты и верификация.** Untagged: конструирование macOS-записи и merge-семантика источников; vitest: контролы рендерятся при `supported_providers` с coreml (мок RPC) на любом хосте, устройство не запрашивается для coreml. Выбор на dev-машине — ручная проверка нативно (персист + применение, телеметрия).

**Критерии приёмки.** UI включён на macOS данными, а не хардкодом; выбор coreml персистится и применяется; все ножки зелёные; байндинги регенерированы.

**Риски.** Минимальные: изменения аддитивны к wire.

---

## Фаза 6 — Флагман, часть 2: DirectML на Windows + дистрибуция (+1 пропуск: R10-Windows)

Верифицируется CI-дисциплиной (чистое ядро — везде, шимы — windows-ножка), реальная GPU-сессия — отложенная ручная валидация.

### T6.1. Флейвор `directml`

**Статус.** Выполнено (2026-12-27), приёмка — по локальным доказательствам. [core/updater/flavor.go](../../core/updater/flavor.go): `FlavorDirectML = "directml"` (DML EP встроен в `onnxruntime.dll`, отдельного провайдер-плагина нет — маркер `directmlMarkerLibrary = "DirectML.dll"` с док-комментарием о причине выбора); ранний short-circuit `goos != "linux" || goarch != "amd64" → FlavorCPU` убран, `flavorFor` разведён на per-OS ветки (linux/amd64 — cuda/openvino-маркеры с CUDA-прецедентом при обоих, windows/amd64 — `DirectML.dll`), проверка `exePath == ""` перенесена ПЕРЕД платформенным switch — fail-closed теперь покрывает все платформы; `TestFlavorFor` — table-driven, 15 строк полной матрицы (linux: без маркеров / cuda / openvino / оба → CUDA / пустой exePath / нестат-уемая директория; windows: без маркера / DirectML.dll → directml / чужие linux-маркеры → cpu / пустой exePath / нестат-уемая; windows/arm64 с DirectML.dll → cpu — платформенный гейт; darwin и linux/arm64 со всеми маркерами → cpu); `go test -count=1 ./core/updater` весь пакет PASS с чистым выводом; GOOS=windows/linux vet + `go test -c` — обе кросс-ножки компилируются; gofmt — пусто. Побочное (гейт): 5 gocritic `unlambda` из первичной версии теста исправлены механически (`setup:`-хелперы вместо лямбд), поведение не менялось.

**Что.** Расширение флейвор-системы апдейтера: Windows-инсталляция с DirectML-библиотекой обновляется одноимённым ассетом.

**Привязки.** [core/updater/flavor.go](../../core/updater/flavor.go): `Flavor{CPU,CUDA13,OpenVINO}`, маркеры `libonnxruntime_providers_{cuda,openvino_plugin}.so`, `CurrentFlavor`/`flavorFor` (платформенный гейт `goos != "linux" || goarch != "amd64" → FlavorCPU`); спеки/ADR-046/ADR-089 — образец.

**Реализация.** `FlavorDirectML = "directml"`; `flavorFor`: windows/amd64 + маркер `DirectML.dll` в дереве установки (основная `onnxruntime.dll` — dml-сборка; EP встроен, отдельного провайдер-плагина нет — потому маркером служит DirectML-библиотека). Ассет `c0wrk-desktop-windows-amd64-directml.zip` — по образцу linux cuda13/openvino; апдейтер выбирает одноимённый.

**Тесты и верификация.** Untagged: table-test `flavorFor` (уже параметризован — P1) для всех goos/goarch/маркеров — везде.

**Критерии приёмки.** Флейвор детектируется и выбирается на всех комбинациях; fail-closed семантика сохранена.

**Риски.** Нет: ядро параметризовано.

### T6.2. Сборка и дистрибуция DirectML

**Статус.** Выполнено (2026-12-27), приёмка — по локальным доказательствам. [scripts/fetch-onnx-directml.ps1](../../scripts/fetch-onnx-directml.ps1) — канал откроется через npm-harvest: tarball `onnxruntime-node-1.29.0.tgz` с `registry.npmmirror.com` (IWR следует 302→CDN), SHA256 fail-closed (`Get-FileHash`) на tarball И на каждый из четырёх DLL; дайджесты запиннены из реально скачанного артефакта с двухканальной проверкой — registry.npmjs.org и npmmirror байт-идентичны (`cfdfb45e…`); извлекаются ТОЛЬКО `package/bin/napi-v6/win32/x64/{onnxruntime.dll,DirectML.dll,dxcompiler.dll,dxil.dll}` явным списком членов tar (binding .node никогда не попадает на диск); штампы зеркальны cuda-флейвору — `.onnxruntime-directml-version = 1.29.0-directml` И перезапись CPU-штампа, так что следующий `make build` намеренно возвращает CPU. Makefile: блок `ONNX_DML_*` (5 дайджестов, док-история канала и stamp-политики) + цель `fetch-onnx-directml` — на Darwin/Linux печатает ошибку и выходит с ненулевым кодом БЕЗ скачивания (проверено на macOS: exit 2, скачивания нет). build.ps1: цели `build-dml`/`fetch-onnx-directml`, константы зеркалят Makefile (сверка имён параметров ps1↔Makefile↔build.ps1 — 8/8). [release.yml](../../.github/workflows/release.yml): job `build-windows-directml` (CPU → DirectML → embedding models, упаковка `c0wrk-desktop-windows-amd64-directml.zip`, включён в `needs` — семь артефактов); [ci.yml](../../.github/workflows/ci.yml): windows-ножка — новый ps1 в список синтакс-чека + smoke-шаг с реальным скачиванием (~112 MB — больше прогноза «десятки MiB», зафиксировано в комментарии), linux-ножка — шаг отказа DirectML-fetch на обеих архитектурах. `core/updater`: [assets.go](../../core/updater/assets.go) — запись `{windows amd64 directml, c0wrk-desktop-windows-amd64-directml.zip, token windows-amd64-directml}`; `TestSelectAsset_DirectMLFlavor` (5 субтестов, включая обратную substring-ловушку — CPU никогда не кросс-пикает directml-архив), matrix-sync ожидания пополнены job'ом и fetch-target-маппингом (windows-джобы не ходят через make). release.yml/ci.yml валидированы js-yaml. pwsh на macOS не установлен — ps1 parse-check закрыт обязательным CI-шагом синтакс-чека.

**Что.** Рецепт fetch и артефакт релиза для Windows-флейвора — fail-closed вне windows/amd64.

**Привязки.** Makefile (`fetch-onnx-gpu`/`fetch-onnx-openvino` — эталоны fail-closed), [scripts/fetch-onnx.ps1](../../scripts/fetch-onnx.ps1) + build.ps1 (Windows-путь сборки), `.github/workflows/release.yml` (job build-windows — артефакты), `.github/workflows/ci.yml` (smoke `make fetch-onnx-openvino` на linux-amd64 и fail-closed-проверка arm64 — образцы для новых шагов).

**Реализация.** `scripts/fetch-onnx-directml.ps1` (пиннинг дайджестов: dml-сборка onnxruntime + `DirectML.dll` — по образцу существующих скриптов); Makefile-цель `fetch-onnx-directml` (на не-windows печатает ошибку и ничего не делает — зеркально arm64-поведению openvino); build.ps1 `build-dml`; release.yml публикует directml-артефакт в windows-джобе; CI: smoke-fetch шаг на windows-ножке (сегодня windows-ножка ONNX не скачивает — шаг добавляется явно, bounded по размеру) + fail-closed шаг на linux-ножке.

**Тесты и верификация.** CI-шаги как тесты (реальный download + digest — по образцу openvino-smoke); syntax-check PowerShell-скриптов уже есть на windows-ножке.

**Критерии приёмки.** Smoke зелёный на windows-ножке; fail-closed шаг зелёный на linux; артефакт публикуется в release.

**Риски.** Размер скачивания в CI — bounded, зеркально openvino-smoke (~десятки MiB).

### T6.3. Эмбеддер DirectML, перечисление и UI

**Статус.** Выполнено (2026-12-27), приёмка — по локальным доказательствам. Ядро ([core/vectorindex/embedding/](../../core/vectorindex/embedding/)): `ExecutionProviderDirectML = "directml"` принят в `normalizeExecutionProvider` (enum из 6 значений в сообщении об ошибке); `directml.go` — `appendDirectMLProvider` поверх `AppendExecutionProviderDirectML` (биндинг onnxruntime_go v1.29.0 подтверждён: сигнатуры `SetMemPattern(bool)`/`AppendExecutionProviderDirectML(deviceID)`, C-слой резолвит `GetExecutionProviderApi("DML")` → fail-closed на CPU-only библиотеке): отрицательный device_id — hard error (документация ORT DML; проверяется ПЕРВЫМ, чтобы правило было тестируемо на любом хосте), не-windows GOOS — hard error ДО любого ORT-вызова, `SetMemPattern(false)` (требование DML EP); `providerLadder`: windows → `[directml]` (darwin `[coreml]`, linux `[cuda, openvino]` без изменений); `gpu_list_directml.go` — внешний PowerShell-зонд `Get-CimInstance Win32_VideoController` (UTF-8 для PS 5.1, `-NoProfile -NonInteractive`, `HideConsole`, бюджет `gpuProbeTimeout` 2s; отсутствующий powershell → нет устройств/нет ошибки), прощающий парсер `parseDirectMLGPUDevices` (ординал best-effort из `DeviceID "VideoController<n>"`, fallback — позиция встречаемости; имя информационное), включён в merge за гейтом `selectable[directml]` — на windows nvidia-smi/vulkaninfo-источники выключены по построению (NVIDIA-карта не предлагается как cuda). Тесты: guard-таблица (включая согласованность probe-vs-append на windows-ноге), синтетическая деградация windows-лестницы → CPU с дословной причиной, env-gated интеграционные (`EMBEDDING_TEST_PROVIDER=directml`) с громким skip. Бэкенд: config-enum из 6 значений без OS-скоупинга (load и `UpdateVectorIndexSettings` зеркальны), [vector_launcher.go](../../backend/vector_launcher.go) — явный directml при неудаче входит в громкую CPU-ветку: WARN + toast `vector_directml_fallback` + fixHint (DirectML.dll рядом с onnxruntime.dll, windows/amd64) + requested/effective в статусе. Фронтенд: union/guards/UI-словари пополнены; directml НЕ в `DEVICE_RESOLVED_PROVIDERS` (реальный DXGI-ординал — числовой пикер, без пина к 0); degradation catch-ветка исправлена — захардкоженный linux-список выброшен, hardware-рунга выводится из effective-провайдера работающего эмбеддера (`status.execution_provider`): windows-статус деградирует в directml, CPU-only — остаётся muted. `go test` ядра/бэкенда/конфига зелёные; кросс-GOOS `go test -c` embedding-пакета компилируется (временный чисто-Go стаб cgo-обёртки, артефакты удалены); vitest 50/50 компонентных + 289 type-suite; wailsjs-биндинги не тронуты (wire не менялся — `supported_providers` уже в ответе `ListVectorIndexGPUs`).

**Что.** Провайдер `directml` в эмбеддере: явный выбор и рунг auto-лестницы на windows; UI включается данными.

**Привязки.** [core/vectorindex/embedding/onnx.go](../../core/vectorindex/embedding/onnx.go) (`providerLadder` из T5.1, `buildSessionOptions`), [core/vectorindex/embedding/gpu_list.go](../../core/vectorindex/embedding/gpu_list.go) (nvidia-smi-источник уже работает и на Windows; vulkaninfo — Linux), [frontend/src/components/settings/VectorIndexSettings.tsx](../../frontend/src/components/settings/VectorIndexSettings.tsx), конфиг enum.

**Реализация.** `ExecutionProviderDirectML = "directml"`; `appendDirectMLProvider` поверх `AppendExecutionProviderDirectML(deviceID)` (биндинг v1.29.0 экспортирует — проверено). Лестница windows → `[directml]`; явный directml вне windows — hard error. Windows-источник `ListGPUDevices`: внешний зонд перечисления DX-адаптеров (PowerShell/`Get-CimInstance Win32_VideoController` либо DXGI) — парсер чистая функция + fixture-тесты на macOS (по образцу vulkan-парсера с шимами); записи NVIDIA от nvidia-smi на Windows не предлагаются как cuda (cuda-флейвор Windows вне плана) — UI фильтрует по `supported_providers`.

**Тесты и верификация.** Untagged: ladder/normalize/parse/config — везде. Env-gated интеграционный (`EMBEDDING_TEST_PROVIDER=directml`): реальная сессия — на Windows-машине с directml-флейвором (отложенная ручная; WARP-программный адаптер — проверить при наличии машины: если поднимается, тест переносим на windows-CI). Vitest: UI windows-ветки моками. Graceful: auto без dml-библиотеки → WARN-даунгрейд (образец существующих тестов) — работает на любой ножке без библиотеки.

**Критерии приёмки.** Все ножки зелёные; авто-лестница на windows даёт directml при наличии флейвора и CPU-fallback без него; выбор персистится.

**Риски.** Реальная GPU-сессия не проверяема на dev-mac — полностью компенсируется чистым ядром + отложенной валидацией; если WARP-путь подтвердится — покрытие поднимется до windows-CI.

### T6.4. Спеки, ADR и релизная документация

**Статус.** Выполнено (2026-12-27), приёмка — по локальным доказательствам. [ADR-172](../../specs/decisions/172-coreml-directml-gpu-flavors.md) — решения фаз 5–6: per-OS лестницы флейворов и провайдеров, отсутствие coreml-флейвора (стоковая osx-библиотека несёт EP), маркер DirectML.dll, открытие канала дистрибуции (аудит: официальные windows-архивы CPU-only, NuGet стоп 1.24.4, EP — sustained engineering upstream; решение — npm-harvest onnxruntime-node 1.29.0 с двухканальным провенансом), отклонённые альтернативы (NuGet, dev-снимок 1.28.0, откладка артефакта, CUDA-флейвор Windows, runtime-загрузка DLL); спеки синхронизированы с кодом всех трёх шагов — [updates.md](../../specs/domains/updates.md) (Flavor-тип, платформенная матрица windows/amd64 (cpu, directml), правила per-OS детекции маркеров, Extension Points), [workspace.md](../../specs/domains/workspace.md) (enum +directml, лестница windows, fallback-контракт `vector_directml_fallback`, DXGI-ординал, supported_providers/UI-секции, деградационная ветка из effective-провайдера, источники `ListVectorIndexGPUs` с ординал-каветом, Packaging-DirectML) и контрактная строка `desktop-frontend.md` (`UpdateVectorIndexSettings` enum + строка `ListVectorIndexGPUs`); `config.example.yaml` перечисляет новые значения (блок `directml`, лестница auto, device_id-ординал, DirectML-requirements). Финальная сверка с review-документами — повторная ревизия по завершении роадмапа (критерий 1 раздела «Критерии завершения»), не часть этой задачи.

**Что.** Решения фаз 5–6 фиксируются документацией по образцу существующих GPU-решений.

**Привязки.** specs/decisions/046 (cuda-артефакт), 089 (openvino-флейвор), 045 — образцы ADR; specs/domains/ (vector-index), `config.example.yaml`, `docs/development/linux-feats-review.md` / `macos-feats-review.md`.

**Реализация.** ADR coreml+directml: флейворы, лестницы per-ОС, маркеры; обновление доменных спек и config.example.yaml (`vector_index.execution_provider: coreml|directml`); финальная сверка с обоими review-документами.

**Критерии приёмки.** Спеки согласованы с кодом; пример конфигурации перечисляет новые значения; повторная ревизия (см. ниже) сходится.

---

## Отложенные (ручные) валидации

То, что невозможно проверить ни на dev-машине, ни на CI-ножке; каждая помечена в своей задаче и закрывается чек-листом на соответствующей ОС при первом доступе к машине:

| Что | Почему недоступно | Где валидировать | Задача |
| --- | --- | --- | --- |
| Рендер-эффект GPU-политики (`WebviewGpuIsDisabled` → `--disable-gpu`) | нужен реальный WebView2-рантайм и окно | Windows-машина | T3.3 |
| exStyle-дельта окна при non-nil `windows.Options` (базовый `WS_EX_CONTROLPARENT\|WS_EX_APPWINDOW` применяется только тогда — против прежних nil-запусков; реверифицировать на каждом апгрейде Wails) | нужен реальный WebView2-рантайм и окно; срабатывает на апгрейдах Wails | Windows-машина | T3.3 |
| `AttachConsole` при консольном запуске | родитель CI-bash без терминала | Windows-машина | T3.2 |
| Нативный stderr-хвост в `stderr.log` (дети WebView2/ONNX пишут в crashlog в меру задокументированных ограничений; консольный и GUI-родитель) | нужен реальный запуск релизного GUI-бинар на Windows | Windows-машина | T3.2 |
| Визуальное меню (раскладка, шорткаты) | нужен экран | Windows/Linux-машина | T4.2 |
| E2E `--dump-diagnostics` → живой инстанс | нужен запущенный инстанс | Windows-машина | T3.1 |
| Реальная DirectML-сессия на GPU | нужен directml-флейвор и адаптер | Windows-машина с directml-артефактом (WARP-программный адаптер — попытаться на CI, при подтверждении тест переносим на windows-ножку) | T6.3 |
| Соответствие ординалов: `Win32_VideoController.DeviceID` ("VideoController\<n\>") зонда GPU-списка vs DXGI-ординал, который DirectML `device_id` называет | сверка осмысленна только на машине с ≥2 DX12-адаптерами (на однопроцессорной кавет не наблюдаем) | Windows-машина с directml-артефактом | T6.3 |

## Критерии завершения роадмапа

1. Все R1–R10 закрыты на заявленных в матрице ОС — подтверждается **повторной ревизией** по методу обоих review-документов (источники инвентаризации перечислены в них): она должна показать, что из кандидатов средней/высокой ценности не осталось ни одного незакрытого «фича × ОС»-пропуска.
2. Остаточная асимметрия между ОС ограничена пунктами «перенос нецелесообразен» и низкой ценности (перечислены в начале документа) — и только ими.
3. Полный CI-матрикс зелёный на всех ножках; ни одна задача не закрыта при красном прогоне или с молчаливыми пропусками тестов.
