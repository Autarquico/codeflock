---
codename: codeflock
title: Cuota del plan de Claude Code
type: task
status: draft
priority: P1
size: M
issue: 309
prs: [312]
related_issues: [309]
sub_issues: []
depends_on: [provider-openrouter-google-harness-quota]
supersedes: []
related_specs: [provider-openrouter-google-harness-quota, models-tui, p2p-peers]
created: 2026-12-20
updated: 2026-12-20
---

# Cuota del plan de Claude Code

## Contexto / problema

Con un login de suscripción, el `/usage` de Claude Code enseña cuánto queda del plan. cflk da la cuota de Claude como `unsupported` (`cmd/cflk/quota.go:25`), así que `cflk peers` y el tui no enseñan lo que más interesa.

**Spike del 2026-12-20**, con el login de un peer Linux (plan Max):
- El binario de Claude Code llama a `GET https://api.anthropic.com/api/oauth/usage` con `Authorization: Bearer <accessToken>` y `anthropic-beta: oauth-2025-04-20`. A veces añade parámetros como `?skip_spend=1`. Guarda la respuesta en caché y no vuelve a preguntar mientras es reciente.
- La respuesta fue un 200 en JSON. `five_hour` y `seven_day` son `{utilization, utilization_precise, resets_at, ...}` o `null`. `utilization` va de 0 a 100 (`36.0`). `resets_at` es RFC 3339 con offset. `five_hour` es `null` si no hay una ventana de 5 h abierta.
- La misma respuesta trae decenas de campos con nombre en clave (`tangelo`, `amber_cistern`…) y un `limits[]` más nuevo. Es una API no documentada y cambia.
- El token del login (`~/.claude/.credentials.json`, `claudeAiOauth`) lleva el scope `user:profile`. `expiresAt` va en milisegundos desde 1970.
- **Sin verificar:** si un token de `claude setup-token` (el que usan los Mac por ssh, #233) puede leer este endpoint.

Codex no entra: su cuota de ChatGPT ya sale de los `rate_limits` del rollout ([provider-openrouter-google-harness-quota](provider-openrouter-google-harness-quota.md)).

## Scope

**Entra:**
- **Lector `usage.ClaudeQuota`** en el peer dueño. El token sale del primero de estos sitios que lo tenga, y ese es el definitivo: si da 401 o 403 no se prueba el siguiente, para no leer la cuota de otra cuenta.
  - `CLAUDE_CODE_OAUTH_TOKEN` del entorno del peer;
  - en Linux, `accessToken` y `expiresAt` de `<CLAUDE_CONFIG_DIR o ~/.claude>/.credentials.json` (`internal/adapters/harness/claude/snapshot.go:24`);
  - en macOS, el ítem del llavero `Claude Code-credentials` (`internal/worker/doctor/doctor.go:44`) con `security find-generic-password -w`.
- **El token no sale del proceso.** No viaja por la red de peers, no se escribe en disco ni en `job.json`, y no aparece en logs, `--json`, MCP ni el texto de un error. Es la primera vez que cflk lee el valor de un login, no solo si existe (`internal/adapters/harness/claude/authstatus.go:100-102`).
- **La petición:**
  - un solo destino, fijo en el código, `https://api.anthropic.com/api/oauth/usage`, con TLS verificado y sin seguir redirecciones;
  - la respuesta se lee hasta 256 KiB.
  - Para los tests, la URL base se inyecta por una costura que el binario no expone.
- **Plazo:** el cliente da 4 s a toda la consulta, ssh incluido (`queryTimeout`, `cmd/cflk/fleet.go:29`). El lector tiene 2 s de punta a punta: llavero, lectura del fichero y HTTP, con el `ctx` propagado y `exec.CommandContext` para `security`. Si vence, Claude sale `unknown` (sin respuesta a tiempo) y el peer contesta igual con la cuota de Codex.
- **El token no se refresca.** Refrescarlo rota el `refreshToken` y puede cerrar el login de Claude Code. Con `expiresAt` pasado sale `unknown` (login caducado), sin llamar.
- **Mapeo a `usage.Quota`:**
  - `five_hour` es una ventana de 300 min y `seven_day` una de 10080 min. `UsedPercent` sale de `utilization` y `ResetsAt` de `resets_at`.
  - La tabla de lo que se responde:

    | Respuesta | Estado | Motivo |
    |---|---|---|
    | `five_hour` y `seven_day` presentes, las dos `null` | `unknown` | sin ventanas abiertas |
    | `five_hour` y `seven_day` ausentes | `unknown` | formato desconocido |
    | una ventana válida y la otra `null` | `ok` | — |
    | `utilization` ausente, `null`, negativo o que no es un número | `unknown` | formato desconocido |
    | `resets_at` ausente o que no es RFC 3339 | `unknown` | formato desconocido |
    | `utilization` mayor de 100 | `ok` | se recorta a 100 con `clamped`, como en Codex |

  - El resto de campos se ignora.
  - `ObservedAt` es la hora de la respuesta.
- **Errores, todos `unknown` con su motivo** y sin el cuerpo de la respuesta:
  - sin token;
  - 401 o 403 (el login no da acceso a la cuota);
  - 429;
  - otro código;
  - sin red o timeout;
  - JSON que no se entiende (formato desconocido).
- **Caché en el disco del peer, de 5 min:** cada consulta remota arranca otro `cflk peer` (`internal/peer/remote/remote.go:1-3`), así que una caché en memoria no sobreviviría.
  - Vive en `<estado del peer>/quota/claude.json` y se escribe con `atomicfile`. Solo guarda el resultado (estado, motivo, ventanas y `observed_at`), nunca el token ni la respuesta.
  - Guarda tanto el `ok` como el `unknown`. Un `unknown` por plazo vencido no se guarda.
  - Dos consultas a la vez pueden pedir las dos; ninguna espera a la otra.
  - La comparten todos los clientes, el tui ([models-tui](models-tui.md)) incluido.
- **Wire:**
  - `source: "api"` nuevo en `HarnessQuota` (`internal/peer/wire/wire.go:1383`), que `Validate` acepta. Claude lo lleva en todos sus estados, también `unknown` y `unsupported`; hoy `quotaWithout` y `wireQuota` fijan `harness` (`cmd/cflk/quota.go:38`, `:71`);
  - Codex sigue siendo `harness`;
  - sale en la 0.9: los peers solo hablan dentro de la misma minor ([peer-versions](peer-versions.md)).
- **Opt-out:** en `~/.config/cflk/config.toml` del peer, como `[notify]`:

  ```toml
  [quota]
  claude_api = false
  ```

  Sin la tabla o sin la clave está activado. Desactivado, Claude vuelve a `unsupported` con el motivo «desactivado en este peer», sin leer el login.
- **Presentación:** sin cambios en `cflk peers`, la cabecera del tui ni `peers_quota`. Ya pintan ventanas, la más llena primero, y la edad de la observación.

**No entra:**
- Las ventanas por modelo (`seven_day_opus`, `seven_day_sonnet`) y `limits[]`: con la misma duración no se distinguirían sin un campo de nombre en el wire.
- `extra_usage` y `spend` (créditos y gasto).
- Refrescar el token, o lanzar `claude` para que lo haga.
- Codex con el login de ChatGPT (ya cubierto por el rollout).
- Elegir peer por cuota en `run --on any`.

**PRs:** uno: lector, caché, `source: "api"`, opt-out y tests.

## Criterios de aceptación

### Scenario: Cuota del plan
- **Given** un peer con el login de Claude Code vigente y la respuesta de la fixture del spike
- **When** ejecuto `cflk peers`
- **Then** veo `claude 36%/7d` con la edad de la observación, sin ventana de 5 h porque `five_hour` es `null`; y `cflk peers --json` lleva `status: "ok"`, `source: "api"` y una sola ventana de 10080 min

### Scenario: Las dos ventanas, la más llena primero
- **Given** una respuesta con `five_hour` al 80 % y `seven_day` al 36 %, y otra con `five_hour` al 36 % y `seven_day` al 80 %
- **When** se pide cada cuota
- **Then** salen las dos ventanas, la de 5 h primero en la primera y la de 7 d primero en la segunda (`internal/cli/quota.go:88-96`)

### Scenario: Login caducado
- **Given** un `expiresAt` pasado
- **When** se pide la cuota
- **Then** sale `unknown` (login caducado), no se hace ninguna petición y `.credentials.json` no cambia

### Scenario: El token no se deja ver
- **Given** un token centinela y respuestas 200, 401, 500, un timeout, un JSON roto y cuerpos y cabeceras que devuelven el token
- **When** se piden la cuota, `cflk peers --json`, `peers_quota` y el texto de cada error
- **Then** el token no aparece en ninguna salida, log ni fichero

### Scenario: Acceso denegado
- **Given** un servidor que contesta 403
- **When** se pide la cuota
- **Then** sale `unknown` con un motivo sin el cuerpo de la respuesta, nunca 0 %

### Scenario: Formato cambiado
- **Given** cada fila de la tabla del mapeo
- **When** se pide la cuota
- **Then** sale el estado y el motivo de esa fila, nunca 0 %

### Scenario: Endpoint lento
- **Given** un servidor que tarda 1,5 s y otro que no contesta, en un peer con Codex
- **When** ejecuto `cflk peers`
- **Then** el primero da la cuota de Claude; con el segundo, Claude sale `unknown` (sin respuesta a tiempo) a los 2 s y la cuota de Codex sale igual

### Scenario: Llavero bloqueado
- **Given** un `security` falso que no termina
- **When** se pide la cuota
- **Then** se corta dentro de los 2 s y sale `unknown` con un motivo sin rutas ni salida del comando

### Scenario: Respuesta enorme o redirección
- **Given** un servidor que contesta 10 MiB, o un 302 a otro host
- **When** se pide la cuota
- **Then** se leen como mucho 256 KiB y la redirección no se sigue: `unknown`

### Scenario: Caché entre procesos
- **Given** una cuota pedida hace 2 min por un `cflk peer` que ya terminó
- **When** otro `cflk peer`, lanzado por ssh desde el tui, la pide
- **Then** no hay una petición HTTP nueva; a los 5 min, sí. Con un reloj controlado en el test.

### Scenario: Desactivado
- **Given** `quota.claude_api: false`
- **When** se pide la cuota
- **Then** Claude sale `unsupported` (desactivado en este peer) sin leer el login

## Notas técnicas / riesgos

- **API no documentada:** puede cambiar o desaparecer sin aviso. Todo fallo es `unknown`; nada se rompe ni bloquea `cflk peers` más allá del timeout.
- **Por verificar en el PR:**
  - si un token de `setup-token` en un Mac por ssh puede leer el endpoint. Si no, en esos peers sale `unknown` con el motivo y se anota en el runbook;
  - que el llavero se pueda leer desde la sesión en la que corre el peer.
- **La fixture:** la respuesta del spike, en `internal/peer/sessions/usage/testdata/claude-oauth-usage.json`, sin `seven_day_breakdown` ni ids. No lleva el token. Los tests la leen con un reloj fijo, para que `resets_at` no la dé por reiniciada.
- La cuota es de la cuenta: dos peers con la misma cuenta enseñan lo mismo, cada uno con la edad de su observación.

## Referencias

- #309
- [provider-openrouter-google-harness-quota](provider-openrouter-google-harness-quota.md), [models-tui](models-tui.md), [peer-versions](peer-versions.md)
