---
codename: codeflock
title: Cuota del harness por peer
type: task
status: shipped
priority: P1
size: S
issue: null
prs: [264]
related_issues: [309]
sub_issues: []
depends_on: [usage-attribution, peer-versions]
supersedes: []
related_specs: [provider-anthropic-openai, models-tui, p2p-peers]
created: 2026-10-10
updated: 2026-12-20
---

# Cuota del harness por peer

## Contexto / problema

Antes de lanzar un Job con `--on` no se sabe qué peer está cerca del límite de su suscripción. Codex escribe en su rollout los `rate_limits` de la cuenta junto a cada `token_count`. El rollout vive en el `CODEX_HOME` de la máquina (`internal/peer/runner/codex.go:51-57`), bajo `sessions/YYYY/MM/DD/` (`internal/adapters/harness/codex/session.go:27-30`, `:71-90`). Ningún código lee hoy esos campos: no aparecen en el árbol ni en las fixtures. Claude Code no escribe nada parecido en su sesión.

Dos trampas del formato:
- **El nombre no dice cuándo se observó:** un rollout se nombra por la hora de creación de la sesión, y uno importado conserva la de su origen (`internal/adapters/harness/codex/session.go:251-262`).
- **Un rollout importado trae la cuota de otro peer:** `move` copia todas las líneas tal cual, salvo `session_meta` y `turn_context` (`:296-313`). Esos `rate_limits` son de la cuenta del peer de origen.

v0.8 enseña la última cuota observada de cada peer en `cflk peers`. OpenRouter y Google, que la versión del Controller incluía, pasan a «Después».

## Scope

**Entra:**
- **Frontera de lo importado:** al importar una sesión (`move`, `internal/peer/sessions/sessions.go:137-153`, y el fork con conversación), el destino guarda en `job.json` `imported: {session_id, bytes}`, la longitud del transcript importado. Lo escribe en el mismo cambio que fija el `session_id` (`cmd/cflk/move_recv.go:318-329`). Es un campo nuevo de esta spec.
- **Op `quota {}`** en cada peer, sin Job:
  - **Codex:** de los rollouts de su `CODEX_HOME`, toma los 20 con el mtime más reciente y lee el último MiB de cada uno. En un rollout que es la sesión de un Job con `imported`, solo cuenta lo que hay después de `bytes`. De todos los `token_count` con `rate_limits`, se queda con el de marca de tiempo más reciente. Es lo mejor posible, no una garantía.
  - Lo extrae el lector de [usage-attribution](usage-attribution.md) (8.1).
  - Responde por harness `{harness, status, reason, source: "harness", windows: [{used_percent, window_minutes, resets_at, clamped}], observed_at}`. `status` es `ok`, `unknown` o `unsupported`.
  - Un porcentaje mayor de 100 en el fichero se recorta a 100 en el peer, con `clamped: true`.
  - **Claude:** `unsupported`, salvo que el PR encuentre una fuente local documentada de Claude Code. No se llama a ninguna API ni se lee el login.
- **El decodificador rechaza** lo que no cuadra:
  - más de 8 harnesses o de 4 ventanas por harness;
  - un `used_percent` fuera de 0–100, un `reason` de más de 256 bytes o fechas que no son RFC 3339;
  - `ok` sin ventanas o sin `observed_at`, y `unknown` o `unsupported` con ventanas o sin `reason`.
- **Reglas de presentación**, las mismas en `cflk peers` y en el [tui](models-tui.md):
  - la ventana que se enseña primero es la más llena de las que no se han reiniciado;
  - una ventana con `resets_at` pasado sale `reiniciada`, sin porcentaje;
  - una observación de más de 1 h es `vieja`, y se enseña con su edad, no como actual.
- **`cflk peers`:** columna `QUOTA` (`internal/cli/jobs.go:372-387`), por ejemplo `codex 71%/7d 42%/5h · hace 3 min`. Un peer que no contesta, `-`; Claude, `unsupported`. `--json` añade `quota` a cada peer (`PeerView`, `internal/cli/jobs.go:85-97`).
- MCP: `peers_quota` (perfil read), con el mismo objeto.

**No entra:**
- OpenRouter y Google («Después» en la [hoja de ruta](../ROADMAP.md)).
- Elegir peer por cuota en `run --on any`.
- Pedir la cuota a la API del provider o lanzar el harness para refrescarla: solo se lee lo que ya escribió.
- Separar lo importado en las sesiones que el usuario trae a mano, fuera de un Job.

**PRs:** uno (8.3a): op, frontera de lo importado y columna en `cflk peers`.

## Criterios de aceptación

### Scenario: Cuota de Codex
- **Given** un peer con rollouts reales, el más reciente con `rate_limits`
- **When** ejecuto `cflk peers`
- **Then** veo el porcentaje de cada ventana, la más llena primero, y la edad de la observación, con fuente `harness`

### Scenario: El rollout más nuevo no es la observación más nueva
- **Given** un rollout creado ayer que sigue escribiendo hoy y uno creado esta mañana que ya no escribe
- **When** se pide la cuota
- **Then** sale la observación de hoy del rollout de ayer

### Scenario: Cuota importada de otra cuenta
- **Given** un Job de Codex movido de un peer con la cuenta A a uno con la cuenta B, que aún no ha hecho ningún turno en B
- **When** se pide la cuota de B
- **Then** no sale la de A: B dice `unknown` o su propia observación anterior

### Scenario: Claude
- **Given** un peer con solo Claude
- **When** ejecuto `cflk peers`
- **Then** su cuota es `unsupported`, nunca 0 %

### Scenario: Sin rollouts
- **Given** un peer con Codex que nunca ha corrido
- **When** se pide la cuota
- **Then** sale `unknown` con el motivo, no 0 %

### Scenario: Respuesta fuera de límites
- **Given** un peer que responde 9 harnesses, un 140 %, `ok` sin ventanas o una fecha que no es RFC 3339
- **When** se decodifica
- **Then** se rechaza como error de protocolo, y el peer sale con cuota `unknown` y el motivo

### Scenario: Otra versión
- **Given** un peer de otra minor
- **When** ejecuto `cflk peers`
- **Then** sale como en [peer-versions](peer-versions.md), sin cuota

## Notas técnicas / riesgos

- **Protocolo:** `quota` es de la 0.8. `hello` no la lleva: [peer-versions](peer-versions.md) lo congela.
- **Por verificar en el PR con fixtures capturadas:** los nombres exactos de los campos de `rate_limits` y de sus ventanas. Un formato que no se reconoce da `unknown (formato desconocido)`.
- La cuota es de la cuenta, no del peer: dos peers con la misma cuenta enseñan lo mismo, cada uno con la edad de su observación.
- La lectura no toma ningún candado de Job ni cambia nada en disco.

## Referencias

- [usage-attribution](usage-attribution.md), [peer-versions](peer-versions.md)
