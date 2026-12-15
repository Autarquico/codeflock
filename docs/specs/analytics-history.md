---
codename: codeflock
title: cflk stats — historial de Jobs
type: task
status: draft
priority: P2
size: S
issue: null
prs: []
related_issues: []
sub_issues: []
depends_on: [peer-versions, p2p-peers]
supersedes: []
related_specs: [usage-attribution, run-insights, fork-compare]
created: 2026-10-10
updated: 2026-12-15
---

# cflk stats — historial de Jobs

## Contexto / problema

No hay forma de saber cuántos Jobs acaban bien, cuánto duran o qué harness rinde mejor en qué repo. Los datos existen, repartidos por los peers:
- `job.json` tiene el estado, el harness, el repo y la gen (`internal/peer/job/job.go:34-58`). [peer-versions](peer-versions.md) añade `created_at` y el `at` de cada entrada de `history`.
- Cada lanzamiento deja `jobs/<id>/launches/<launch>/started.json` y `exit.json` (`internal/peer/job/store.go:46-59`), con `started_at`, `exited_at` y `exit_code` (`internal/worker/execwrap/files.go:103-130`). `job.json` solo apunta al último (`Launch`, `internal/peer/job/job.go:54`), pero los directorios de los anteriores se quedan.

Pero `cflk clean` borra entero un Job `done` o `stopped` (`cmd/cflk/move_clean.go:61-62`), y con él su historia. v0.8 agrega por peer lo que hay y guarda un resumen de lo que se limpia.

## Scope

**Entra:**
- **Resumen al limpiar:** `cflk clean` añade una línea a `history.jsonl`, en la raíz de estado (`~/.local/state/cflk`, o `CFLK_STATE_DIR`: `cmd/cflk/jobs.go:33-34`, `internal/peer/job/store.go:31-38`), antes de borrar.
  - La línea: `{job, repo, harness, state, gen, created_at, cleaned_at, launches: [{started_at, exited_at, exit_code}]}`, como mucho 4 KiB. Si hay más lanzamientos de los que caben, se guardan los últimos y su número total.
  - Se escribe con `O_APPEND`, fichero 0600, bajo el candado de arranque que `clean` ya toma (`cmd/cflk/move_clean.go:39-43`). Si la escritura falla, `clean` falla sin borrar nada.
  - Solo para lo que se borra entero: un Job `moved` conserva su registro y lo cuenta su dueño.
- **Op `stats {since}`** en cada peer:
  - Responde un registro por Job con `created_at` o algún lanzamiento dentro de `since`, de `jobs/` y de `history.jsonl`, con la forma de la línea anterior. Se excluyen los `moved`, para no contar dos veces un Job que cambió de peer.
  - Va en el cuerpo, como el listado de `ps` (`MaxListBody` y `MaxListedJobs`, `internal/peer/wire/wire.go:43-46`). Si hay más registros, se devuelven los más recientes y la respuesta lo dice (`truncated`).
  - El decodificador acota cada registro: estado de la lista cerrada (`internal/peer/job/job.go:15-25`), fechas RFC 3339 y 64 lanzamientos como mucho.
- **`cflk stats [--by harness|peer|repo] [--since 30d] [--json]`:**
  - Pregunta a todos los peers en paralelo y agrupa en local.
  - Por grupo: Jobs, éxito = `done` / (`done` + `failed`), con los terminados por `pull --finish` dentro de `done`; duración activa (la suma de `exited_at − started_at` de sus lanzamientos), p50 y p95; y lanzamientos por Job.
  - Un grupo con menos de 5 Jobs terminados sale marcado `muestra pequeña`, sin porcentaje.
  - Los peers que no contestan se listan aparte, como en `ps`, y el total dice que es parcial.
  - Un Job sin `created_at` (de la 0.5) usa el `started_at` de su primer lanzamiento y se marca `fecha aproximada`.
- MCP: `jobs_stats` (perfil read).

**No entra:**
- Tokens agregados: `--by` sobre el uso de [usage-attribution](usage-attribution.md) queda para otra versión.
- Tiempo en cola: en la red de peers no hay cola.
- Rotar o recortar `history.jsonl`.
- Reconstruir la historia de Jobs limpiados antes de la 0.8.

**PRs:** uno (8.5).

## Criterios de aceptación

### Scenario: Tasa de éxito
- **Given** un fixture con 6 Jobs `done` (2 por `pull --finish`), 2 `failed` y 3 `stopped` del mismo harness
- **When** ejecuto `cflk stats --by harness`
- **Then** el éxito es 6/8, y los `stopped` cuentan como Jobs pero no en el éxito

### Scenario: Muestra pequeña
- **Given** un repo con 3 Jobs terminados
- **When** ejecuto `cflk stats --by repo`
- **Then** su fila sale `muestra pequeña`, sin porcentaje

### Scenario: Lo limpiado se cuenta
- **Given** un Job `done` con dos lanzamientos
- **When** ejecuto `cflk clean <job>` y después `cflk stats`
- **Then** el Job ya no está en `jobs/`, `history.jsonl` tiene su línea con los dos lanzamientos, y cuenta en las estadísticas

### Scenario: Sin escritura no se borra
- **Given** un `history.jsonl` que no se puede escribir
- **When** ejecuto `cflk clean <job>`
- **Then** falla y el Job sigue entero

### Scenario: Un Job movido cuenta una vez
- **Given** un Job movido de A a B y terminado en B
- **When** ejecuto `cflk stats --by peer`
- **Then** cuenta solo en B

### Scenario: Peer que no contesta
- **Given** tres peers, uno apagado
- **When** ejecuto `cflk stats`
- **Then** veo las cifras de los otros dos, el apagado en `unreachable` y el total marcado como parcial

### Scenario: Registro hostil
- **Given** un peer que responde un estado que no existe o 65 lanzamientos en un registro
- **When** se decodifica
- **Then** se rechaza como error de protocolo y ese peer sale en `unreachable` con el motivo

## Notas técnicas / riesgos

- **Protocolo:** `stats` es de la 0.8 y añade el campo `since` a la cabecera, que solo esa op admite.
- Un Job `failed` o `lost` no se puede limpiar (`cmd/cflk/move_clean.go:47-49`) y sigue en `jobs/`, así que cuenta desde ahí.
- La duración activa solo es exacta si los lanzamientos anteriores siguen en `launches/`. Nada los borra hoy aparte de `clean`.
- `history.jsonl` es un resumen, no un registro de auditoría: un peer puede editarlo y nadie lo firma.

## Referencias

- [peer-versions](peer-versions.md), [p2p-peers](p2p-peers.md), [usage-attribution](usage-attribution.md)
