---
codename: codeflock
title: cflk stats — historial de Jobs
type: task
status: shipped
priority: P2
size: M
issue: null
prs: [270]
related_issues: []
sub_issues: []
depends_on: [peer-versions, p2p-peers]
supersedes: []
related_specs: [usage-attribution, run-insights, fork-compare]
created: 2026-10-10
updated: 2026-12-20
---

# cflk stats — historial de Jobs

## Contexto / problema

No hay forma de saber cuántos Jobs acaban bien, cuánto duran o qué harness rinde mejor en qué repo. Los datos existen, repartidos por los peers:
- `job.json` tiene el estado, el harness, el repo y la gen (`internal/peer/job/job.go:34-58`). [peer-versions](peer-versions.md) añade `created_at` y el `at` de cada entrada de `history`.
- Cada lanzamiento deja `jobs/<id>/launches/<launch>/started.json` y `exit.json` (`internal/peer/job/store.go:46-59`), con `started_at`, `exited_at` y `exit_code` (`internal/worker/execwrap/files.go:103-130`).
- `job.json` solo apunta al último lanzamiento (`Launch`, `internal/peer/job/job.go:54`), y al llegar un Job movido lo vacía (`cmd/cflk/move_recv.go:326-327`). Los directorios de los lanzamientos anteriores se quedan en cada peer donde corrieron. `clean` de un Job `moved` conserva su directorio (`cmd/cflk/move_clean.go:61-64`).
- Los ficheros no siempre están: un lanzamiento puede acabar sin `started.json` si el agente no arrancó (`internal/peer/runner/runner.go:246-256`), y `exit_code` es nulo cuando lo terminó una señal (`internal/worker/execwrap/files.go:118-123`).

Además, `cflk clean` borra entero un Job `done` o `stopped` (`cmd/cflk/move_clean.go:61-62`), y con él su historia. v0.8 agrega por peer lo que hay y guarda un resumen de lo que se limpia.

## Scope

**Entra:**
- **Resumen de un Job**, la misma forma en la op y en el fichero: `{job, repo, harness, state, gen, moved, created_at, cleaned_at, active_ns, launches, started, last: [{started_at, exited_at, exit_code, signal}]}`.
  - `active_ns` es la suma de `exited_at − started_at` de los lanzamientos de este peer que tienen las dos marcas. `launches` cuenta todos, y `started` los que tienen `started.json`.
  - Un lanzamiento sin `started.json` no suma duración y cuenta como `no arrancó`. Uno sin `exit.json` (el actual, o uno cortado por un reinicio) no suma: si el Job es `running` o `waiting` se marca `en curso`, y si no, `sin fin`.
  - `exit_code` nulo con `signal` es una salida por señal.
  - `last` guarda los 16 lanzamientos más recientes, solo para enseñar. Las cifras salen de `active_ns` y los contadores, así que recortar `last` no cambia nada.
- **Resumen al limpiar:** `cflk clean` añade el resumen a `history.jsonl`, en la raíz de estado (`~/.local/state/cflk`, o `CFLK_STATE_DIR`: `cmd/cflk/jobs.go:33-34`, `internal/peer/job/store.go:31-38`), antes de borrar.
  - Un candado propio, `history.lock`, serializa a todos los que escriben. El candado de arranque es por Job (`internal/peer/job/store.go:121-128`) y no basta.
  - Escribe una sola línea con `O_APPEND`, de 4 KiB como mucho, en un fichero 0600, y hace `fsync` antes de borrar nada. Si la escritura falla, `clean` falla sin borrar.
  - **Reintentos y cortes:** un `clean` que falla a medias (`cmd/cflk/move_clean.go:45-64`) y se repite añade otra línea. Al leer, las líneas se deduplican por `job` y gana la última. Si el Job sigue en `jobs/`, gana su registro. Una última línea cortada por un apagón se ignora.
  - Solo para lo que se borra entero: un Job `moved` conserva su registro.
- **Op `stats {since}`** en cada peer:
  - Responde el resumen de cada Job con `created_at` o algún lanzamiento dentro de `since`, de `jobs/` y de `history.jsonl`. Incluye los `moved` con `moved: true`: aportan los lanzamientos que corrieron aquí, pero su estado no cuenta.
  - **En el protocolo:** un resultado `stats: {count, truncated}` en `Response`, con el cuerpo de resúmenes acotado a `MaxListBody` y `MaxListedJobs` (`internal/peer/wire/wire.go:43-46`). Hoy solo `Listing` admite ese cuerpo y lo decodifica como `[]JobView` (`:454-460`, `:756-773`). El cuerpo de `stats` se decodifica en su propio tipo con `strictKeys` y `DisallowUnknownFields`, como `decodeJobs` (`:777-788`), y `Expect` exige ese resultado solo para `stats`.
  - `since` es un campo nuevo de la cabecera que solo esa op admite. Si hay más Jobs que el límite, van los más recientes con `truncated: true`.
  - **El decodificador rechaza un resumen** con un id que no pasa `job.ValidID`, un estado fuera de la lista (`internal/peer/job/job.go:15-25`), un `repo` o `harness` que no pasa los patrones de `wire` (`internal/peer/wire/wire.go:169-174`), fechas que no son RFC 3339 o con `exited_at` anterior a `started_at`, contadores negativos o con `started > launches`, o más de 16 entradas en `last`.
- **`cflk stats [--by harness|peer|repo] [--since 30d] [--json]`:**
  - Pregunta a todos los peers en paralelo y agrupa en local. Deduplica por `job`: el estado sale del registro que no es `moved`, y la duración es la suma de `active_ns` de todos los peers. Así un Job que fue de A a B y volvió a A cuenta una vez, con la duración de los tres tramos.
  - Por grupo: Jobs; éxito = `done` / (`done` + `failed`), con los terminados por `pull --finish` dentro de `done`; duración activa por Job, p50 y p95; y lanzamientos por Job, con los `no arrancó` aparte.
  - `--by peer` usa el peer dueño.
  - **Resultados parciales:**
    - un grupo con menos de 5 Jobs terminados sale `muestra pequeña`, sin porcentaje;
    - los peers que no contestan se listan aparte, como en `ps`, y un Job con tramos en uno de ellos sale con la duración `parcial`;
    - una respuesta `truncated` marca el total como parcial.
  - Un Job sin `created_at` (de la 0.5) usa el `started_at` de su primer lanzamiento y se marca `fecha aproximada`.
- MCP: `jobs_stats` (perfil read).

**No entra:**
- Tokens agregados por grupo: «Después», también en [usage-attribution](usage-attribution.md).
- Tiempo en cola: en la red de peers no hay cola.
- Rotar o recortar `history.jsonl`.
- Reconstruir la historia de Jobs limpiados antes de la 0.8.

**PRs:** uno (8.5).

## Criterios de aceptación

### Scenario: Tasa de éxito
- **Given** un fixture con 6 Jobs `done` (2 por `pull --finish`), 2 `failed` y 3 `stopped` del mismo harness
- **When** ejecuto `cflk stats --by harness`
- **Then** el éxito es 6/8, y los `stopped` cuentan como Jobs pero no en el éxito

### Scenario: Lanzamientos incompletos
- **Given** un Job con un lanzamiento sin `started.json`, uno terminado por señal y uno en curso
- **When** ejecuto `cflk stats --json`
- **Then** solo el de la señal suma duración, el primero cuenta como `no arrancó` y el último como `en curso`

### Scenario: Muestra pequeña
- **Given** un repo con 3 Jobs terminados
- **When** ejecuto `cflk stats --by repo`
- **Then** su fila sale `muestra pequeña`, sin porcentaje

### Scenario: Lo limpiado se cuenta
- **Given** un Job `done` con dos lanzamientos
- **When** ejecuto `cflk clean <job>` y después `cflk stats`
- **Then** el Job ya no está en `jobs/`, `history.jsonl` tiene su línea y cuenta en las estadísticas

### Scenario: Clean repetido
- **Given** un `clean` que escribió su línea y falló al borrar un worktree
- **When** lo repito con éxito y ejecuto `cflk stats`
- **Then** `history.jsonl` tiene dos líneas del Job y cuenta una vez

### Scenario: Sin escritura no se borra
- **Given** un `history.jsonl` que no se puede escribir
- **When** ejecuto `cflk clean <job>`
- **Then** falla y el Job sigue entero

### Scenario: Dos cleans a la vez
- **Given** dos Jobs limpiados a la vez en el mismo peer
- **When** acaban
- **Then** `history.jsonl` tiene dos líneas completas, sin mezclarse

### Scenario: Ida y vuelta
- **Given** un Job que corrió en A, se movió a B, corrió y volvió a A, donde terminó
- **When** ejecuto `cflk stats --by peer`
- **Then** cuenta una vez, en A, con la duración de los tres tramos; con B apagado, la duración sale `parcial`

### Scenario: Registro hostil
- **Given** un peer que responde un id que no es de Job, un estado que no existe, un repo de 5 KiB, un `exited_at` anterior al `started_at` o 17 entradas en `last`
- **When** se decodifica
- **Then** se rechaza como error de protocolo y ese peer sale en `unreachable` con el motivo

## Notas técnicas / riesgos

- **Protocolo:** `stats` es de la 0.8, y la regla de «misma minor» separa la 0.7.
- Un Job `failed` o `lost` no se puede limpiar (`cmd/cflk/move_clean.go:47-49`) y sigue en `jobs/`, así que cuenta desde ahí.
- `history.jsonl` es un resumen, no un registro de auditoría: un peer puede editarlo y nadie lo firma.

## Referencias

- [peer-versions](peer-versions.md), [p2p-peers](p2p-peers.md), [usage-attribution](usage-attribution.md)
