---
codename: codeflock
title: Tokens por Job
type: task
status: shipped
priority: P1
size: M
issue: null
prs: [262, 263]
related_issues: []
sub_issues: []
depends_on: [p2p-peers, peer-versions]
supersedes: []
related_specs: [provider-openrouter-google-harness-quota, run-insights, models-tui, fork-compare]
created: 2026-10-10
updated: 2026-12-20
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
  - Localiza la sesión como hoy (`sessions.Local.Find`, `internal/peer/sessions/sessions.go:67-98`), sin una segunda regla de rutas. Claude puede tener copias de la sesión en varios directorios de proyecto y `findClaude` se queda con la escrita más tarde (`internal/peer/sessions/harnesses.go:61-78`); el lector usa la misma.
  - **Claude:** las líneas `assistant` con `message.usage` y `message.model`, deduplicadas por `message.id` (la misma respuesta puede ocupar varias líneas). Suma también los transcripts de `subagents/`.
  - **Codex:** los rollouts actuales apuntan cada respuesta en una línea `token_usage_record` con su `model`, su `response_id` y su `usage`: el lector suma por modelo, una vez por `response_id`. En 45 rollouts de una máquina real, esa suma coincide con el último `thread_token_usage` en todos. Un rollout más antiguo, sin esas líneas, se reparte por las diferencias entre `token_count` consecutivos: cada diferencia va al modelo del último `turn_context` anterior (`internal/adapters/harness/codex/session.go:35`) o, sin ninguno, a `desconocido`; si el total baja, es un reinicio y se cuenta desde 0. Codex cuenta la caché leída dentro de `input_tokens` (`total_tokens` = `input_tokens` + `output_tokens` en los rollouts reales): el lector la resta de la entrada para no contarla dos veces. El mismo recorrido extrae los `rate_limits` que usa [la cuota](provider-openrouter-google-harness-quota.md).
  - Una última línea a medio escribir se ignora con la regla de `ScanTranscript` (`internal/adapters/harness/sessionscan.go:19-29`). Cualquier otra línea que no sea JSON deja la sesión no observable; no es un error del comando.
  - Resultado por modelo: entrada, salida, caché leída y caché escrita, cada una opcional. Un campo que el harness no escribió es ausente, no 0.
  - Fixtures reales anonimizadas (sin texto, ids sustituidos, sin rutas ni horas reales), en `internal/peer/sessions/usage/testdata/`:
    - una sesión de Claude con respuestas repetidas en varias líneas y un subagente;
    - un rollout de Codex con `token_usage_record`.
    - Ninguno de los rollouts reales cambia de modelo ni reinicia el total. El reparto por diferencias del formato antiguo se prueba con un rollout escrito a mano.
  - **Se borra el uso del Controller, también el de los eventos:**
    - `CollectUsage`: los dos `usage.go`, el método de la interfaz (`internal/adapters/harness/adapter.go:68-69`) y `Unsupported.CollectUsage` (`internal/adapters/harness/unsupported.go:112-113`).
    - Los eventos de uso de `Events`: la llamada a `usageEvents` (`internal/adapters/harness/claude/events.go:150`), el bloque de Codex (`internal/adapters/harness/codex/events.go:69-80`; `uncached` pasa al lector) y `EventUsage` (`internal/adapters/harness/events.go:33`).
    - La capacidad `UsageEvents` (`internal/adapters/harness/capabilities.go:24-25`, `claude/claude.go:62`, `codex/codex.go:49`) y sus comprobaciones en `harnesstest` (`internal/adapters/harness/harnesstest/output.go:99-109`, `:211`) y `fakeharness` (`internal/testutil/fakeharness/adapter.go:266-282`, `script.go:209-242`).
    - Ningún código de `internal/peer` ni de `cmd/cflk` llama a `Events`, así que nada del peer depende de ellos.
- **Op `usage {job, gen}` (8.2)** en el peer dueño:
  - `gen` es obligatoria (`genRequired`): con 0, `ExpectGen` no comprueba nada (`internal/peer/job/job.go:116-121`). Bajo el candado del Job la comprueba y lee la sesión de `session_id` con el harness del Job.
  - Caché en `jobs/<id>/usage.json` (0600). Su clave es la ruta resuelta del transcript más el inventario completo de ficheros de la sesión (transcript y cada subagente, con tamaño y mtime): un subagente nuevo o una copia más nueva la invalidan.
  - Respuesta `usage: {status, reason, models: [{model, input, output, cache_read, cache_write}]}`, con `status` `ok` o `not_observable`. Es un resultado más de `Response` (`internal/peer/wire/wire.go:423`): cuenta en el «un solo resultado» de `Validate` (`:454-480`) y `Expect` solo lo acepta para `usage`, del Job pedido (`:515`). Va en la cabecera, sin cuerpo. Límites: 16 modelos, nombres de 128 bytes con un patrón cerrado, `reason` de 256 bytes, cifras ≥ 0, y sin `models` si no es `ok`.
- **`cflk show <job>`:** una fila `tokens` con el total y una por modelo. Si el Job no se localiza, `show` falla como hoy (`cmd/cflk/fleet.go:493-496`); si se localiza pero la op falla, la fila dice `error (<motivo>)`.
- **`cflk ps --json --usage`:** cada Job listado lleva su `usage`, pedido al dueño con como mucho 4 ops a la vez por peer. Tres salidas distintas: `ok`, `not_observable` (lo dice el dueño) y `error` (la op falló). Los Jobs de un peer que no contesta no están en la lista (`cmd/cflk/fleet.go:196-205`): el peer sale en `unreachable`, como hoy. Sin `--usage`, `ps` no cambia.
- **«No observable» nunca es 0:** un Job sin `session_id`, una sesión que no está o un formato que no se entiende salen como `no observable (<motivo>)`; en JSON, sin cifras.
- **Sesiones que viajan:** un Job movido lleva su conversación (`move` importa la sesión, `internal/peer/sessions/sessions.go:137-153`), así que el uso cubre todas sus generaciones.
- **Forks:** esta spec añade `forked_from.conversation` (`true` si el fork importó la conversación, [fork-compare](fork-compare.md)). Solo entonces `show` avisa de que el uso incluye lo heredado.
- MCP: `jobs_get` acepta `usage: true` y devuelve el mismo objeto (perfil read).

**No entra:**
- Dinero: ni precios ni coste estimado de suscripciones.
- Separar en un fork lo heredado de lo propio.
- Tokens agregados por harness, peer o repo: «Después», también en [analytics-history](analytics-history.md).

**PRs:** dos.
- 8.1: lector de sesiones, fixtures y borrado del uso del Controller.
- 8.2: op `usage`, caché, `show` y `ps --json --usage`.

## Criterios de aceptación

### Scenario: Tokens de un Job de Claude
- **Given** un fixture real de Claude con varias respuestas, dos de ellas en dos líneas con el mismo `message.id`, y un subagente
- **When** se lee su uso
- **Then** cada respuesta cuenta una vez, el subagente suma y el total por modelo coincide con el calculado a mano

### Scenario: Codex con cambio de modelo
- **Given** un rollout que apunta cada respuesta con su modelo, con dos modelos y una respuesta escrita dos veces; y un rollout antiguo, solo con totales, que cambia de modelo, tiene un `token_count` antes del primer `turn_context` y reinicia el total
- **When** se lee su uso
- **Then** en el primero cada respuesta cuenta una vez, para su modelo; en el segundo cada modelo tiene las diferencias de sus turnos, la primera va a `desconocido` y el reinicio cuenta desde 0
- Los dos rollouts están escritos a mano: ninguno real de los disponibles cambia de modelo.

### Scenario: Sesión a medio escribir
- **Given** una sesión cuya última línea está cortada
- **When** se lee
- **Then** se ignora esa línea y el resto cuenta; una línea rota en medio deja el Job `no observable`

### Scenario: No observable y error
- **Given** un Job sin `session_id`, otro cuyo dueño falla al responder y un peer apagado
- **When** ejecuto `cflk ps --json --usage`
- **Then** el primero sale `not_observable` con el motivo, el segundo `error`, ninguno con cifras, y el peer apagado en `unreachable`

### Scenario: Resume sin duplicados
- **Given** un Job de Claude movido dos veces y reanudado con `--resume` en cada destino
- **When** se lee su uso
- **Then** cada respuesta cuenta una sola vez, en todas sus generaciones

### Scenario: Caché
- **Given** un uso ya calculado
- **When** se pide otra vez sin cambios, después tras una respuesta nueva y después tras crearse un subagente
- **Then** la primera vez no se relee la sesión; las otras dos sí, y el total crece

### Scenario: Gen obligatoria
- **Given** una petición `usage` sin `gen`, con `gen: 0` o con una gen pasada
- **When** llega al dueño
- **Then** las dos primeras se rechazan como error de protocolo y la tercera como gen obsoleta

### Scenario: Respuesta fuera de límites
- **Given** un peer que responde 17 modelos, una cifra negativa o `models` con `not_observable`
- **When** se decodifica la respuesta
- **Then** se rechaza como error de protocolo y el Job sale `error`

### Scenario: Otra versión
- **Given** un Job en un peer de otra minor
- **When** pido su uso
- **Then** se rechaza como en [peer-versions](peer-versions.md) y el Job sale `error`

## Notas técnicas / riesgos

- **Protocolo:** `usage` es de la 0.8, y la regla de «misma minor» separa la 0.7. La op tiene su forma en `shapes` (`internal/peer/wire/wire.go:143`) y pasa por el decodificador estricto (`DisallowUnknownFields`, `:597`).
- Lo que el dueño responde son cifras y nombres de modelo: se validan y se imprimen con `printable` (`internal/cli/root.go:156-163`), nunca se interpretan.
- **Formatos que cambian:** los de Claude y Codex no son públicos. Un formato que el lector no reconoce da `no observable (formato desconocido)`, con la versión del harness en el motivo.
- **Verificado en 8.1 con sesiones reales:**
  - Claude repite el mismo `message.id` con el mismo `usage` en varias líneas: 3078 de 3078 repeticiones en 40 sesiones.
  - Codex apunta cada respuesta (`token_usage_record`) y su suma es el total del hilo.
  - Codex cuenta la caché dentro de la entrada.
- **Queda sin verificar:** si el total del formato antiguo se reinicia al reanudar. El lector lo trata como un reinicio.
- Por comprobar en 8.2, en la flota con `realcli`: que el `--resume` de una sesión importada no reescribe líneas antiguas con ids nuevos, lo que rompería la deduplicación.

## Referencias

- [p2p-peers](p2p-peers.md), [peer-versions](peer-versions.md), [fork-compare](fork-compare.md)
