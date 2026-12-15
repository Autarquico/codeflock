---
codename: codeflock
title: Tokens por Job
type: task
status: draft
priority: P1
size: M
issue: null
prs: []
related_issues: []
sub_issues: []
depends_on: [p2p-peers, peer-versions]
supersedes: []
related_specs: [provider-openrouter-google-harness-quota, run-insights, models-tui, fork-compare]
created: 2026-10-10
updated: 2026-12-15
---

# Tokens por Job

## Contexto / problema

Hoy no se sabe cuántos tokens ha gastado un Job. El código de uso que existe es del Controller: `CollectUsage` lee el fichero de eventos stream-json de un Run (`h.EventsPath`, `internal/adapters/harness/claude/usage.go:40-64`, `internal/adapters/harness/codex/usage.go:12-37`). Un peer no lanza así: el agente corre interactivo en tmux (`internal/peer/runner/codex.go:37`) y no hay fichero de eventos. Lo que queda es la sesión nativa del harness, que `job.json` ya nombra (`session_id`, `internal/peer/job/job.go:39`):
- **Claude Code:** `<config>/projects/<dir>/<id>.jsonl` (`internal/adapters/harness/claude/sessionid.go:66-73`, `internal/peer/sessions/harnesses.go:61-96`), más `<id>/subagents/**` (`internal/adapters/harness/claude/session.go:20-60`).
- **Codex:** `CODEX_HOME/sessions/YYYY/MM/DD/rollout-<hora>-<id>.jsonl` (`internal/adapters/harness/codex/session.go:27-30`, `internal/peer/sessions/harnesses.go:120-151`), en el `CODEX_HOME` de la máquina (`internal/peer/runner/codex.go:51-57`).

v0.8 lee los tokens de ahí, en el peer dueño, y los enseña en `show` y en `ps --json --usage`.

## Scope

**Entra:**
- **Lector de sesiones (8.1):** paquete nuevo `internal/peer/sessions/usage`.
  - Localiza la sesión como hoy (`sessions.Local.Find`, `internal/peer/sessions/sessions.go:67-98`), sin una segunda regla de rutas.
  - **Claude:** las líneas `assistant` con `message.usage` y `message.model`, deduplicadas por `message.id` (la misma respuesta puede ocupar varias líneas). Suma también los transcripts de `subagents/`.
  - **Codex:** el último `token_count`, con su total acumulado, y el modelo de los `turn_context` (`internal/adapters/harness/codex/session.go:35`). El mismo recorrido extrae los `rate_limits` que usa [la cuota](provider-openrouter-google-harness-quota.md).
  - Una última línea a medio escribir se ignora con la regla de `ScanTranscript` (`internal/adapters/harness/sessionscan.go:19-29`). Cualquier otra línea que no sea JSON deja la sesión no observable; no es un error del comando.
  - Resultado por modelo: entrada, salida, caché leída y caché escrita, cada una opcional. Un campo que el harness no escribió es ausente, no 0.
  - Los nombres exactos de los campos los fijan fixtures reales anonimizados que añade este PR. Las de hoy no traen uso: no hay `usage` en `internal/adapters/harness/claude/testdata/session/` ni `token_count` en `internal/adapters/harness/codex/testdata/session/`.
  - **Se borra el `CollectUsage` del Controller:** los dos `usage.go`, el método de la interfaz (`internal/adapters/harness/adapter.go:68-69`), `Unsupported.CollectUsage` (`internal/adapters/harness/unsupported.go:112-113`), la capacidad `UsageEvents` (`internal/adapters/harness/capabilities.go:24-25`, `claude/claude.go:62`, `codex/codex.go:49`), su comprobación en `harnesstest` (`internal/adapters/harness/harnesstest/output.go:99-109`) y en `fakeharness` (`internal/testutil/fakeharness/adapter.go:274`), y lo que solo ellos usen.
- **Op `usage {job, gen}` (8.2)** en el peer dueño:
  - Bajo el candado del Job comprueba la gen (`ExpectGen`, `internal/peer/job/job.go:116-121`) y lee la sesión de `session_id` con el harness del Job.
  - Caché en `jobs/<id>/usage.json` (0600), válida mientras el tamaño y el mtime de cada fichero leído no cambien.
  - Respuesta `usage: {observable, reason, models: [{model, input, output, cache_read, cache_write}]}`, un resultado más de `Response` (`internal/peer/wire/wire.go:423`, con su `Validate` en `:454` y su `Expect` en `:515`). Límites: 16 modelos, nombres de 128 bytes con un patrón cerrado, `reason` de 256 bytes, cifras ≥ 0.
- **`cflk show <job>`:** una fila `tokens` con el total y una por modelo. **`cflk ps --json --usage`:** cada Job lleva su `usage`, pedido al dueño con como mucho 4 ops a la vez por peer. Sin `--usage`, `ps` no cambia.
- **«No observable» nunca es 0:** un Job sin `session_id`, una sesión que no está, un formato que no se entiende o un peer que no contesta salen como `no observable (<motivo>)`; en JSON, `observable: false` sin cifras.
- **Sesiones que viajan:** un Job movido lleva su conversación (`move` importa la sesión, `internal/peer/sessions/sessions.go:137-153`), así que el uso cubre todas sus generaciones. Un fork con conversación ([fork-compare](fork-compare.md)) cuenta también lo heredado, y `show` lo dice si el Job tiene `forked_from`.
- MCP: `jobs_get` acepta `usage: true` y devuelve el mismo objeto (perfil read).

**No entra:**
- Dinero: ni precios ni coste estimado de suscripciones.
- Separar en un fork lo heredado de lo propio.
- Agregados por harness, peer o repo: son de [analytics-history](analytics-history.md).

**PRs:** dos.
- 8.1: lector de sesiones, fixtures y borrado de `CollectUsage`.
- 8.2: op `usage`, caché, `show` y `ps --json --usage`.

## Criterios de aceptación

### Scenario: Tokens de un Job de Claude
- **Given** un fixture real de Claude con varias respuestas, dos de ellas en dos líneas con el mismo `message.id`, y un subagente
- **When** se lee su uso
- **Then** cada respuesta cuenta una vez, el subagente suma y el total por modelo coincide con el calculado a mano

### Scenario: Tokens de un Job de Codex
- **Given** un rollout real con varios `token_count`
- **When** se lee su uso
- **Then** el total es el del último `token_count`, con el modelo del `turn_context`

### Scenario: Sesión a medio escribir
- **Given** una sesión cuya última línea está cortada
- **When** se lee
- **Then** se ignora esa línea y el resto cuenta; una línea rota en medio deja el Job `no observable`

### Scenario: No observable
- **Given** un Job sin `session_id`, o cuya sesión no está en el peer
- **When** ejecuto `cflk show <job>` y `cflk ps --json --usage`
- **Then** veo `no observable` con el motivo, y en JSON `observable: false` sin ninguna cifra

### Scenario: Resume sin duplicados
- **Given** un Job de Claude movido dos veces y reanudado con `--resume` en cada destino
- **When** se lee su uso
- **Then** cada respuesta cuenta una sola vez, en todas sus generaciones

### Scenario: Caché
- **Given** un uso ya calculado
- **When** se pide otra vez sin que la sesión cambie, y después tras una respuesta nueva
- **Then** la primera vez no se relee la sesión; la segunda sí, y el total crece

### Scenario: Respuesta fuera de límites
- **Given** un peer que responde 17 modelos o una cifra negativa
- **When** se decodifica la respuesta
- **Then** se rechaza como error de protocolo y el Job sale `no observable`

### Scenario: Otra versión
- **Given** un Job en un peer de otra minor
- **When** pido su uso
- **Then** se rechaza como en [peer-versions](peer-versions.md) y el Job sale `no observable`

## Notas técnicas / riesgos

- **Protocolo:** `usage` es de la 0.8, y la regla de «misma minor» separa la 0.7. La op tiene su forma en `shapes` (`internal/peer/wire/wire.go:143`) y pasa por el decodificador estricto (`DisallowUnknownFields`, `:597`).
- Lo que el dueño responde son cifras y nombres de modelo: se validan y se imprimen con `printable` (`internal/cli/root.go:156-163`), nunca se interpretan.
- **Formatos que cambian:** los de Claude y Codex no son públicos. Un formato que el lector no reconoce da `no observable (formato desconocido)`, con la versión del harness en el motivo.
- Por comprobar en 8.2, en la flota con `realcli`: que el `--resume` de una sesión importada no reescribe líneas antiguas con ids nuevos, lo que rompería la deduplicación.

## Referencias

- [p2p-peers](p2p-peers.md), [peer-versions](peer-versions.md), [fork-compare](fork-compare.md)
