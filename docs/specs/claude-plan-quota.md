---
codename: codeflock
title: Cuota del plan de Claude Code y Codex
type: task
status: draft
priority: P1
size: M
issue: 309
prs: [312, 313, 316]
related_issues: [309]
sub_issues: []
depends_on: [provider-openrouter-google-harness-quota]
supersedes: []
related_specs: [provider-openrouter-google-harness-quota, models-tui, p2p-peers]
created: 2026-12-20
updated: 2026-12-22
---

# Cuota del plan de Claude Code y Codex

## Contexto / problema

Con un login de suscripción, el `/usage` de Claude Code enseña cuánto queda del plan. cflk da la cuota de Claude como `unsupported` (`cmd/cflk/quota.go:25`), así que `cflk peers` y el tui no enseñan lo que más interesa.

**Spike del 2026-12-20**, con el login de un peer Linux (plan Max):
- El binario de Claude Code llama a `GET https://api.anthropic.com/api/oauth/usage` con `Authorization: Bearer <accessToken>` y `anthropic-beta: oauth-2025-04-20`. A veces añade parámetros como `?skip_spend=1`. Guarda la respuesta en caché y no vuelve a preguntar mientras es reciente.
- La respuesta fue un 200 en JSON. `five_hour` y `seven_day` son `{utilization, utilization_precise, resets_at, ...}` o `null`. `utilization` va de 0 a 100 (`36.0`). `resets_at` es RFC 3339 con offset. `five_hour` es `null` si no hay una ventana de 5 h abierta.
- La misma respuesta trae decenas de campos con nombre en clave (`tangelo`, `amber_cistern`…) y un `limits[]` más nuevo. Es una API no documentada y cambia.
- El token del login (`~/.claude/.credentials.json`, `claudeAiOauth`) lleva el scope `user:profile`. `expiresAt` va en milisegundos desde 1970.
- **Sin verificar:** si un token de `claude setup-token` (el que usan los Mac por ssh, #233) puede leer este endpoint.

**Codex**, ampliado el 2026-12-20: hoy su cuota sale de los `rate_limits` del rollout ([provider-openrouter-google-harness-quota](provider-openrouter-google-harness-quota.md)), que solo se escriben cuando Codex corre. Un peer que lleva un día sin usarlo enseña una cuota `vieja`. Spike con el login de ChatGPT (plan Plus) de un peer Linux:
- El binario de Codex contiene `wham/usage`, `primary_window`, `secondary_window`, `used_percent`, `limit_window_seconds` y `reset_after_seconds`.
- `GET https://chatgpt.com/backend-api/wham/usage` con `Authorization: Bearer <tokens.access_token>` y `ChatGPT-Account-Id: <tokens.account_id>` de `$CODEX_HOME/auth.json` (`auth_mode: "chatgpt"`) da un 200 en JSON.
- `rate_limit.primary_window` y `rate_limit.secondary_window` son `{used_percent, limit_window_seconds, reset_after_seconds, reset_at}`. `used_percent` va de 0 a 100 (`0`, `6`), `limit_window_seconds` es 18000 o 604800 y `reset_at` va en segundos desde 1970.
- La respuesta trae también `email`, `user_id` y `account_id`: datos personales que no se guardan ni viajan.
- **Sin verificar:** si hace falta `ChatGPT-Account-Id`, y qué pasa con las credenciales en el llavero (`cli_auth_credentials_store`).

## Scope

**Entra:**
- **Lector `usage.ClaudeQuota`** en el peer dueño. El token sale del primero de estos sitios que lo tenga, y ese es el definitivo: si da 401 o 403 no se prueba el siguiente, para no leer la cuota de otra cuenta.
  - `CLAUDE_CODE_OAUTH_TOKEN` del entorno del peer;
  - en Linux, `accessToken` y `expiresAt` de `<CLAUDE_CONFIG_DIR o ~/.claude>/.credentials.json` (`internal/adapters/harness/claude/snapshot.go:24`);
  - en macOS, el ítem del llavero `Claude Code-credentials` (`internal/worker/doctor/doctor.go:44`) con `security find-generic-password -w`, cuya salida es el mismo JSON que `.credentials.json`: de ella salen `claudeAiOauth.accessToken` y `expiresAt`. Hoy doctor solo mira si el ítem existe, sin `-w` (`:418`).
- **La credencial no sale del proceso:** el `accessToken`, el `refreshToken` y todo lo que dan `.credentials.json` o `security -w`. No viaja por la red de peers, no se escribe en disco ni en `job.json`, y no aparece en logs, `--json`, MCP ni el texto de un error. Los motivos que viajan por el wire son textos fijos, nunca el texto de un error de `net/http` o de `exec`, como ya hace Codex (`cmd/cflk/quota.go:61-62`). Es la primera vez que cflk lee el valor de un login, no solo si existe (`internal/adapters/harness/claude/authstatus.go:100-102`).
- **La petición:**
  - un solo destino, fijo en el código, `https://api.anthropic.com/api/oauth/usage`, con TLS verificado y sin seguir redirecciones;
  - la respuesta se lee hasta 256 KiB.
  - Para los tests, la URL base se inyecta por una costura que el binario no expone.
- **Lector `usage.CodexPlanQuota`** en el peer dueño, con las mismas reglas que Claude salvo:
  - el token sale de `<CODEX_HOME>/auth.json` (`p.sessions.ConfigDir(codex.ID)`, `cmd/cflk/quota.go:42`), solo con `auth_mode: "chatgpt"`. Con una API key o sin `auth.json` no se pregunta;
  - la petición va solo a `https://chatgpt.com/backend-api/wham/usage`, con `ChatGPT-Account-Id` si `account_id` existe;
  - no se mira la caducidad: un 401 es `unknown` (login caducado o rechazado). Tampoco se refresca: el `refresh_token` es de Codex;
  - `primary_window` y `secondary_window` son ventanas de `limit_window_seconds / 60` minutos; `ResetsAt` sale de `reset_at`. Una ventana ausente o `null` no sale; las dos ausentes, o un `used_percent`, `limit_window_seconds` o `reset_at` que no es un número, dan formato desconocido. Lo demás de la respuesta se ignora;
  - la caché va en `<estado del peer>/quota/codex.json`, con la clave sobre el origen, el `CODEX_HOME` y el token.
- **Codex con dos fuentes:** si la API da `ok`, sale esa, con `source: "api"`. Si no (sin login de ChatGPT, error o plazo vencido), sale la lectura de los rollouts de hoy, con `source: "harness"`. Si los rollouts tampoco tienen nada, `unknown` con el motivo de los rollouts. El opt-out es `[quota] codex_api = false`: Codex vuelve a leer solo los rollouts. Un `codex_api` que no es booleano hace lo mismo, sin leer `auth.json`: ante la duda no se envía la credencial. Cada clave vale solo para su harness: una inválida no cambia el otro.
- **Plazo:** el cliente da 4 s a la op `quota` de cada peer remoto, ssh incluido; el descubrimiento, `hello` y la cuota local van aparte (`queryTimeout`, `cmd/cflk/fleet.go:29`). Los dos lectores corren a la vez y comparten 2 s de punta a punta: llavero, lectura de ficheros y HTTP, con el `ctx` propagado y `exec.CommandContext` para `security`. Los rollouts de Codex se leen antes, sin red. Si vence el plazo, Claude sale `unknown` (sin respuesta a tiempo) y Codex sale con sus rollouts; el peer contesta igual. Esto solo se garantiza mientras el plazo de fuera siga vivo: si el arranque por ssh se come los 4 s (`cmd/cflk/fleet.go:815-818`), la consulta entera falla como hoy y el peer sale `unknown` en todos sus harnesses (`:359-360`). Con la caché vigente, el lector contesta sin red.
- **El token no se refresca.** Refrescarlo rota el `refreshToken` y puede cerrar el login de Claude Code. Con `expiresAt` pasado sale `unknown` (login caducado), sin llamar.
- **Mapeo a `usage.Quota`:**
  - `five_hour` es una ventana de 300 min y `seven_day` una de 10080 min. `UsedPercent` sale de `utilization` y `ResetsAt` de `resets_at`.
  - La tabla de lo que se responde:

    | Respuesta | Estado | Motivo |
    |---|---|---|
    | `five_hour` y `seven_day` presentes, las dos `null` | `unknown` | sin ventanas abiertas |
    | `five_hour` y `seven_day` ausentes | `unknown` | formato desconocido |
    | una ventana válida y la otra `null` o ausente | `ok` | solo la válida |
    | una ventana válida y la otra malformada | `unknown` | formato desconocido: se descarta la respuesta entera |
    | una `null` y la otra ausente | `unknown` | sin ventanas abiertas |
    | `utilization: 0` | `ok` | 0 % es un valor real |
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
  - **Una entrada por credencial:** la caché guarda una clave, los primeros bytes de `sha256` sobre el origen, el `CLAUDE_CONFIG_DIR` y el token, cada uno con su longitud delante para que no se confundan, como `verdictFile` (`cmd/cflk/sshlogin.go:110-120`). El origen es entorno, fichero (con su `CLAUDE_CONFIG_DIR`) o llavero. Otra cuenta, otro `CLAUDE_CONFIG_DIR` o un login nuevo cambian la clave y la entrada no vale, también si era un `unknown`. La clave se guarda tal cual, y de ella no se puede sacar el token. El fichero es 0600, en un directorio 0700.
  - El opt-out y el login caducado se miran antes que la caché.
  - Los 5 min cuentan desde que se guarda la entrada. Una entrada ilegible es una caché vacía, y no poder escribirla no estropea la respuesta.
- **Wire:**
  - `source: "api"` nuevo en `HarnessQuota` (`internal/peer/wire/wire.go:1383`), que `Validate` acepta. Claude lo lleva en todos sus estados, también `unknown` y `unsupported`; hoy `quotaWithout`, `wireQuota` y `quotaUnknown` fijan `harness` (`cmd/cflk/quota.go:38`, `:71`, `:105-109`). La fuente se elige en un solo sitio, por harness;
  - Codex lleva `api` o `harness` según de dónde salió su cuota;
  - sale en la 0.9: los peers solo hablan dentro de la misma minor ([peer-versions](peer-versions.md)).
- **Opt-out:** en `~/.config/cflk/config.toml` del peer, como `[notify]`:

  ```toml
  [quota]
  claude_api = false
  codex_api = false
  ```

  Sin la tabla o sin la clave está activado. Desactivado, Claude vuelve a `unsupported` con el motivo «desactivado en este peer», sin leer el login.
- **Presentación:** sin cambios en `cflk peers`, la cabecera del tui ni `peers_quota`. Ya pintan ventanas, la más llena primero, y la edad de la observación.
- **Lo que se promete, por escrito:** hoy la guía (`docs/guide/cli.md:51`) y `peers_quota` (`internal/mcp/tools.go:139`) dicen que no se pregunta nada a ningún provider. Las dos pasan a decir que, para Claude y Codex, el peer dueño pregunta a `api.anthropic.com` y a `chatgpt.com` con su propio login y reutiliza el resultado 5 min por credencial; que dos consultas a la vez o un reintento tras un plazo vencido pueden preguntar otra vez; y cómo desactivarlo. `cflk peers`, `peers_list` y `peers_quota` piden la cuota (`cmd/cflk/fleet.go:322-343`); así se quedan, con la caché como tope.
- **`cflk doctor` no pide la cuota:** hoy pasa por `Peers` (`cmd/cflk/doctor_peers.go:27`, `internal/cli/doctor.go:41`, `:78`) y su ayuda dice que sin `--fix` no cambia nada (`:31`). Usa el listado sin cuota: no ejecuta el lector, no saca el valor del token, no pregunta a la API ni escribe la caché. Conserva sus comprobaciones del login (`internal/worker/doctor/doctor.go:387-418`).
- **Configuración inválida:** un `claude_api` que no es booleano es un error de configuración, como un `[notify]` inválido (`internal/peer/notify/notify.go:47-63`): Claude sale `unknown` con el motivo y no se pregunta.

**No entra:**
- Las ventanas por modelo (`seven_day_opus`, `seven_day_sonnet`) y `limits[]`: con la misma duración no se distinguirían sin un campo de nombre en el wire.
- `extra_usage` y `spend` (créditos y gasto).
- Refrescar el token, o lanzar `claude` para que lo haga.
- Los créditos de Codex (`credits`, `spend_control`) y `model_usage`.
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
- **Given** un `accessToken` y un `refreshToken` centinela y respuestas 200, 401, 500, un timeout, un JSON roto y cuerpos y cabeceras que devuelven el token
- **When** se piden la cuota, `cflk peers --json`, `peers_quota` y el texto de cada error
- **Then** el token no aparece en ninguna salida, log ni fichero

### Scenario: Acceso denegado
- **Given** un servidor que contesta 403
- **When** se pide la cuota
- **Then** sale `unknown` con un motivo sin el cuerpo de la respuesta, no un 0 % inventado

### Scenario: Formato cambiado
- **Given** cada fila de la tabla del mapeo
- **When** se pide la cuota
- **Then** sale el estado y el motivo de esa fila: ningún dato ausente o inválido se convierte en un 0 % inventado

### Scenario: Endpoint lento
- **Given** un servidor que tarda 1,5 s y otro que no contesta, en un peer con Codex
- **When** ejecuto `cflk peers`
- **Then** el primero da la cuota de Claude; con el segundo, Claude sale `unknown` (sin respuesta a tiempo) a los 2 s y Codex sale con la cuota de sus rollouts

### Scenario: Arranque lento por ssh
- **Given** un dialer de test que tarda 2,5 s en arrancar el peer y un endpoint que no contesta
- **When** el cliente pide la op `quota` a ese peer
- **Then** a los 4 s de empezar la op vence el plazo de fuera y el peer sale `unknown` en todos sus harnesses, Claude con `source: "api"` y Codex con `harness`

### Scenario: Sin arranque lento
- **Given** un dialer de test que tarda 0,5 s y un endpoint que no contesta
- **When** el cliente pide la op `quota`
- **Then** Codex sale con su cuota y Claude `unknown` (sin respuesta a tiempo)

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

### Scenario: Cuota de Codex por la API
- **Given** un peer con el login de ChatGPT de Codex y la respuesta de la fixture del spike
- **When** ejecuto `cflk peers`
- **Then** veo `codex 6%/7d 0%/5h` con la edad de la observación, y `--json` lleva `source: "api"`, una ventana de 300 min y otra de 10080

### Scenario: Codex sin API
- **Given** un peer con Codex con API key, o con un login de ChatGPT cuyo endpoint da 401, y rollouts con `rate_limits`
- **When** se pide la cuota
- **Then** Codex sale con la cuota de los rollouts y `source: "harness"`, como en la 0.8

### Scenario: Codex sin nada
- **Given** un peer con Codex sin login de ChatGPT y sin rollouts
- **When** se pide la cuota
- **Then** sale `unknown` con el motivo de los rollouts, no un 0 % inventado

### Scenario: Datos personales de Codex
- **Given** la respuesta del spike, con `email`, `user_id` y `account_id`
- **When** se pide la cuota, `cflk peers --json` y `peers_quota`, y se lee la caché
- **Then** ninguno de los tres aparece en la salida ni en el disco

### Scenario: Otra cuenta
- **Given** una cuota en caché de hace 1 min con el token de la cuenta A
- **When** se pide con el de la cuenta B, con otro `CLAUDE_CONFIG_DIR`, o tras un login nuevo después de un `unknown` guardado
- **Then** se vuelve a preguntar y nunca sale la cuota de A

### Scenario: Caché del unknown
- **Given** caché vacía, el mismo token y un servidor que contesta primero 403, o primero tarde (plazo vencido)
- **When** se pide la cuota dos veces seguidas
- **Then** con el 403 hay una sola petición; con el plazo vencido, dos

### Scenario: Doctor no pregunta
- **Given** un login vigente y la caché vacía
- **When** ejecuto `cflk doctor`
- **Then** no hay ninguna petición al endpoint ni se escribe la caché

### Scenario: MCP lo dice
- **Given** la descripción de `peers_quota` y la guía de `cflk peers`
- **When** se leen
- **Then** dicen que Claude y Codex preguntan a `api.anthropic.com` y `chatgpt.com`, que reutiliza el resultado 5 min y cómo desactivarlo; un test con caché vacía y respuesta guardable cuenta las peticiones HTTP de `peers_list` y `peers_quota` seguidos: una

### Scenario: Configuración inválida
- **Given** `[quota] claude_api = "no"`
- **When** se pide la cuota
- **Then** Claude sale `unknown` con el motivo de configuración y no se lee el login ni se pregunta

### Scenario: Desactivado
- **Given** `quota.claude_api: false`
- **When** se pide la cuota
- **Then** Claude sale `unsupported` (desactivado en este peer) sin leer el login

## Notas técnicas / riesgos

- **API no documentada:** puede cambiar o desaparecer sin aviso. Todo fallo es `unknown`; nada se rompe ni bloquea `cflk peers` más allá del timeout.
- **Por verificar en el PR:**
  - si un token de `setup-token` en un Mac por ssh puede leer el endpoint. Si no, en esos peers sale `unknown` con el motivo y se anota en el runbook;
  - que el llavero se pueda leer desde la sesión en la que corre el peer.
- **Las fixtures:** las respuestas de los spikes, en `internal/peer/sessions/usage/testdata/claude-oauth-usage.json` (sin `seven_day_breakdown` ni ids) y `codex-wham-usage.json` (con `email`, `user_id` y `account_id` falsos). Ninguna lleva el token. Los tests la leen con un reloj fijo, para que `resets_at` no la dé por reiniciada.
- La cuota es de la cuenta: dos peers con la misma cuenta enseñan lo mismo, cada uno con la edad de su observación.

## Referencias

- #309
- [provider-openrouter-google-harness-quota](provider-openrouter-google-harness-quota.md), [models-tui](models-tui.md), [peer-versions](peer-versions.md)
