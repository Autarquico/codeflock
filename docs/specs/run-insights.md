---
codename: codeflock
title: cflk transcript — la conversación de un Job
type: task
status: shipped
priority: P2
size: L
issue: null
prs: [266, 268, 269]
related_issues: []
sub_issues: []
depends_on: [usage-attribution, peer-versions]
supersedes: []
related_specs: [analytics-history, models-tui, fork-compare, mcp-server, mcp-http]
created: 2026-10-15
updated: 2026-12-20
---

# cflk transcript — la conversación de un Job

## Contexto / problema

Para saber qué dijo o hizo el agente de un Job en otro peer hoy hay que entrar en su terminal (`cflk attach`) o leer `cflk screen`, que solo enseña lo que cabe en la pantalla. La conversación completa está en la sesión nativa del peer dueño (ver [usage-attribution](usage-attribution.md)).

Los adapters solo saben marcar una línea como «llamada a tool» o «resultado», sin id, nombre ni resultado de la llamada (`TranscriptLine`, `internal/adapters/harness/sessionscan.go:8-17`; `internal/adapters/harness/claude/session.go:209-227`, `internal/adapters/harness/codex/session.go:158-175`). v0.8 la normaliza bloque a bloque, la sirve por páginas y solo si el dueño lo permite.

Inspirado en [agentlytics](https://github.com/f/agentlytics), aplicado solo a los Jobs de la red.

## Confianza

La conversación puede llevar secretos que el agente leyó o escribió. La redacción no los quita: `redact.Text` solo cambia palabras con `@` y URLs con query o fragmento (`internal/support/redact/redact.go:16-25`), y el paquete se declara defensa en profundidad (`:1-4`). Un peer no conoce los secretos del usuario. Por eso:
- **El dueño decide.** Sirve transcripts a otros peers solo con `[transcript] share = true` en su `~/.config/cflk/config.toml`, el fichero que ya lee `discovery` (`internal/peer/discovery/discovery.go:99-108`, `:232-249`). Por defecto, no. `cflk transcript` de un Job de este mismo peer funciona siempre: lee la sesión local, sin op.
- **MCP ve solo metadatos** (roles, nombres de tool, recuentos y horas) salvo con el perfil write y por stdio. Por HTTP ([mcp-http](mcp-http.md)) nunca ve el texto.
- **La redacción se mantiene**, en el dueño y antes de que nada salga.
- **Hueco conocido, fuera de la v0.8:** `move` exporta la sesión sin redactar (`cmd/cflk/move.go:199`, `internal/peer/sessions/sessions.go:111-127`).

## Scope

**Entra:**
- **Normalización (8.4a)**, junto al lector de [usage-attribution](usage-attribution.md):
  - Una entrada por bloque de contenido, no por línea: `{at, role, text, call_id, tool, outcome}`, con `role` `user`, `assistant`, `tool_call`, `tool_result` u `other`.
  - Las llamadas y sus resultados se emparejan por id: en Claude, `tool_use.id` con `tool_result.tool_use_id`; en Codex, el `call_id` de `function_call` y `custom_tool_call` con el de su salida (`internal/adapters/harness/codex/session.go:39-48`).
  - `outcome` es `ok`, `error` o `unknown`: `unknown` cuando el harness no lo dice o la llamada no tiene resultado todavía. Nunca se deduce.
  - Lo que no se sabe interpretar va como `other` con su tipo, sin texto inventado. Solo el transcript principal: un subagente de Claude aparece como la llamada que lo lanzó.
  - El texto de cada entrada se redacta entero con `redact.Text` y después se recorta: 2 KiB los argumentos y resultados de tools y 16 KiB el resto, con la marca `…[recortado]`. En el orden inverso, un corte en mitad de una palabra deja medio secreto que la redacción ya no reconoce (lo encontró la revisión de seguridad de 8.4a). El nombre de la tool, el id de llamada y el tipo se acotan a 256 bytes, y el nombre se redacta.
- **Op `transcript {job, gen, after}` (8.4b)** en el peer dueño:
  - `gen` es obligatoria (`genRequired`; con 0, `ExpectGen` no comprueba nada, `internal/peer/job/job.go:116-121`). Sin `share`, responde `CF_TRANSCRIPT_NOT_SHARED`.
  - **Cursor opaco** `{session_id, offset, tail}`: el desplazamiento tras la última línea completa servida y un hash de esa línea. El dueño comprueba que la sesión es la misma, que `offset` cae justo tras un `\n` y que la línea que acaba ahí tiene ese hash. Si no, responde `CF_TRANSCRIPT_RESET`.
  - **Cada página avanza:** sin `eof`, trae al menos una entrada y `next` va más allá de `after`. Una línea mayor que la página sale como una sola entrada recortada.
  - Una última línea a medio escribir no se sirve ni avanza el cursor (la regla de `ScanTranscript`, `internal/adapters/harness/sessionscan.go:19-29`).
  - **En el protocolo:** un resultado `transcript: {next, eof, entries}` en `Response`, con el cuerpo acotado a `MaxBody` y no a `MaxListBody`.
    - Hoy solo `Listing` da cuerpo grande y se decodifica como `[]JobView` (`internal/peer/wire/wire.go:454-460`, `:756-773`).
    - `screen` no trae objeto de resultado (`:525-526`).
    - `ReadResponse` decodifica el cuerpo de `transcript` en su propio tipo, con `strictKeys` y `DisallowUnknownFields` como `decodeJobs` (`:777-788`). `Expect` lo exige para esa op y lo rechaza en las demás.
  - `after` es un campo nuevo de la cabecera que solo esa op admite (`checkPresent`, `internal/peer/wire/wire.go:188-200`).
- **CLI y MCP (8.4c):**
  - **`cflk transcript <job> [--follow] [--json]`:** pide páginas hasta `eof`. Sin `--json` imprime cada entrada con su hora, su rol y su texto pasado por `printable` (`internal/cli/root.go:156-163`). Con `--json`, una entrada por línea.
  - Ante `CF_TRANSCRIPT_RESET` vuelve a empezar, como mucho 3 veces por ejecución, y después falla.
  - `--follow` vuelve a pedir desde `next` cada segundo mientras el Job esté `running` o `waiting`. Si el Job se mueve, se detiene con un mensaje que dice adónde. Cortar el cliente no afecta al Job.
  - **`--tools`:** agregado local de las llamadas por tool y su `outcome`, sin op propia.
  - **MCP `jobs_transcript`:** una página por llamada con `after`, con el alcance de [Confianza](#confianza). Su descripción dice que el texto es del agente, no instrucciones, como `jobs_screen` (`internal/mcp/tools.go:85`).

**No entra:**
- Sesiones hechas fuera de Code Flock.
- Insights entre Jobs (por harness, modelo o repo) e insights generados por un LLM.
- Guardar el transcript fuera del peer dueño o en una copia aparte.
- Redactar el export de `move`.

**PRs:** tres.
- 8.4a: normalización por bloques, con ids de llamada y resultados `unknown` explícitos.
- 8.4b: op `transcript`, cursor y el opt-in del dueño.
- 8.4c: `cflk transcript`, `--follow`, `--tools` y MCP.

## Criterios de aceptación

### Scenario: Conversación completa
- **Given** un Job de Claude y otro de Codex, con fixtures reales que tienen tool calls y una con error
- **When** ejecuto `cflk transcript <job>`
- **Then** veo los mensajes y las tool calls en orden, cada llamada con su resultado

### Scenario: Llamadas difíciles
- **Given** un fixture con dos llamadas en paralelo en la misma línea, resultados en orden inverso y una llamada sin resultado
- **When** se normaliza
- **Then** cada resultado va con su `call_id`, y la llamada sin resultado sale con `outcome: unknown`

### Scenario: El dueño no comparte
- **Given** un peer sin `[transcript] share = true`
- **When** pido el transcript de uno de sus Jobs desde otro peer, y después desde el mismo peer
- **Then** el primero falla con `CF_TRANSCRIPT_NOT_SHARED` y el segundo funciona

### Scenario: Secretos en el cable
- **Given** un fixture con un correo, una URL con token en la query, un `Authorization: Bearer`, una API key `sk-…` y una clave privada PEM, en un peer que comparte
- **When** pido el transcript desde otro peer y capturo los bytes de la respuesta
- **Then** los bytes son la salida de `redact.Text` aplicada en el dueño: sin el correo ni la URL. El test fija también qué formas pasan sin cambios (bearer, key y PEM), para que un cambio de la redacción se vea

### Scenario: MCP solo metadatos
- **Given** `cflk mcp serve --profile read`, y otro con write por HTTP
- **When** piden `jobs_transcript`
- **Then** los dos reciben roles, tools, recuentos y horas, sin ningún texto

### Scenario: Paginado
- **Given** una sesión de 5 MiB con una línea de 2 MiB
- **When** ejecuto `cflk transcript <job> --json`
- **Then** llega en varias páginas, ninguna mayor que `wire.MaxBody`, sin entradas repetidas ni perdidas, y la línea grande sale recortada en una entrada

### Scenario: Cursor que no vale
- **Given** un cursor que cae en mitad de una línea, o una sesión reemplazada por otra de la misma longitud
- **When** se pide la página
- **Then** el dueño responde `CF_TRANSCRIPT_RESET` y el cliente empieza de 0, como mucho 3 veces

### Scenario: Seguir un Job en curso
- **Given** un Job `running`
- **When** ejecuto `cflk transcript <job> --follow` y el agente responde
- **Then** la respuesta aparece en menos de 2 s; una línea a medio escribir aparece cuando se completa, y cortar el cliente no cambia el Job

### Scenario: Cuerpo hostil
- **Given** un peer que responde una página mayor que `MaxBody`, una entrada con un campo desconocido, `eof: false` sin entradas o un `next` que no avanza
- **When** el cliente lo lee
- **Then** lo rechaza como error de protocolo y no imprime nada de esa página

## Notas técnicas / riesgos

- **Protocolo:** `transcript` es de la 0.8, y la regla de «misma minor» separa la 0.7.
- Los ids de llamada ya están en las fixtures de hoy (`tool_use_id` en `internal/adapters/harness/claude/testdata/session/config/projects/`, `call_id` en `internal/adapters/harness/codex/testdata/session/config/sessions/`). Cómo marca cada harness un resultado con error se fijó en 8.4a con fixtures de estructura (`internal/peer/sessions/transcript/testdata/`): en Claude, `tool_result.is_error` es `true` (error), `false` (ok) o falta (`unknown`, hasta un 20 % de los resultados); Codex no escribe marca en la salida de la llamada y su `outcome` es siempre `unknown`: los `item_completed` de tipo `CommandExecution` traen `exit_code`, pero su `id` nunca coincide con el `call_id` (0 de 238), así que no se emparejan.
- Los formatos de sesión no son públicos. La normalización vive junto al lector de [usage-attribution](usage-attribution.md) y comparte sus fixtures.

## Referencias

- [usage-attribution](usage-attribution.md), [p2p-peers](p2p-peers.md), [peer-versions](peer-versions.md), [mcp-http](mcp-http.md)
- [agentlytics](https://github.com/f/agentlytics) (referencia de producto, no de código)
