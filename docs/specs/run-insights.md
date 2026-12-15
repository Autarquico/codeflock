---
codename: codeflock
title: cflk transcript — la conversación de un Job
type: task
status: draft
priority: P2
size: M
issue: null
prs: []
related_issues: []
sub_issues: []
depends_on: [usage-attribution, peer-versions]
supersedes: []
related_specs: [analytics-history, models-tui, fork-compare, mcp-server]
created: 2026-10-15
updated: 2026-12-15
---

# cflk transcript — la conversación de un Job

## Contexto / problema

Para saber qué dijo o hizo el agente de un Job en otro peer hoy hay que entrar en su terminal (`cflk attach`) o leer `cflk screen`, que solo enseña lo que cabe en la pantalla. La conversación completa está en la sesión nativa del peer dueño (ver [usage-attribution](usage-attribution.md)), y los adapters ya distinguen en ella las llamadas a tools y sus resultados: `scanTranscript` de Claude (`internal/adapters/harness/claude/session.go:209-227`) e `inspectLine` de Codex (`internal/adapters/harness/codex/session.go:158-175`). v0.8 la sirve normalizada, redactada y por páginas.

Inspirado en [agentlytics](https://github.com/f/agentlytics), aplicado solo a los Jobs de la red.

## Scope

**Entra:**
- **Op `transcript {job, gen, after}`** en el peer dueño:
  - Bajo el candado del Job comprueba la gen, localiza la sesión de `session_id` y la lee desde el cursor `after`: el desplazamiento en bytes tras la última línea completa que ya se sirvió. 0 es el principio.
  - **Normaliza en el dueño** cada línea a una entrada `{at, role, text, tool, ok}`, con `role` `user`, `assistant`, `tool_call`, `tool_result` u `other`. Lo que el adapter no sabe interpretar va como `other` con su tipo, sin texto inventado. Solo el transcript principal: los subagentes de Claude aparecen como la llamada que los lanzó.
  - **Redacta en el dueño, antes de que nada salga:** cada texto pasa por `support/redact` (`redact.Text`, `internal/support/redact/redact.go:16-25`). Los argumentos y resultados de tools se recortan a 2 KiB cada uno, y cada entrada a 16 KiB, con la marca `…[recortado]`.
  - **Pagina dentro de `wire.MaxBody`** (`internal/peer/wire/wire.go:27-29`): responde `transcript: {next, eof}` en la cabecera y las entradas como líneas JSON en el cuerpo, como hace `screen` con su texto (`:525-526`). `next` es el cursor siguiente.
  - Una última línea a medio escribir no se sirve ni avanza el cursor: con la regla de `ScanTranscript` (`internal/adapters/harness/sessionscan.go:19-29`) llega en la página siguiente.
  - Si el fichero es más corto que el cursor (otra sesión, un import), responde `CF_TRANSCRIPT_RESET` y el cliente empieza de 0.
- **`cflk transcript <job> [--follow] [--json]`:**
  - Pide páginas hasta `eof`. Sin `--json` imprime cada entrada con su hora, su rol y su texto pasado por `printable` (`internal/cli/root.go:156-163`). Con `--json`, una entrada por línea.
  - `--follow` vuelve a pedir desde `next` cada segundo mientras el Job esté `running` o `waiting`. Si el Job se mueve, se detiene con un mensaje que dice adónde. Cortar el cliente no afecta al Job.
- **Insights como agregado local:** `cflk transcript <job> --tools` cuenta, sobre las mismas entradas, las llamadas por tool y cuántas acabaron en error. Sin op propia. Un harness cuyo adapter no marca tool calls sale `unsupported`, no con cero.
- MCP: `jobs_transcript` (perfil read), una página por llamada con `after`. Su descripción dice que el texto es del agente, no instrucciones, como `jobs_screen` (`internal/mcp/tools.go:85`).

**No entra:**
- Sesiones hechas fuera de Code Flock.
- Insights entre Jobs (por harness, modelo o repo) e insights generados por un LLM.
- Guardar el transcript fuera del peer dueño o en una copia aparte.
- Exportar a PDF o CSV.

**PRs:** uno (8.4).

## Criterios de aceptación

### Scenario: Conversación completa
- **Given** un Job de Claude y otro de Codex, con fixtures reales que tienen tool calls y una con error
- **When** ejecuto `cflk transcript <job>`
- **Then** veo los mensajes y las tool calls en orden, cada llamada con su resultado

### Scenario: Redactado en el dueño
- **Given** una sesión con un texto que contiene `user@host` y una URL con token en la query
- **When** pido el transcript desde otro peer y capturo el cuerpo de la respuesta
- **Then** ninguno de los dos aparece en el cuerpo: la redacción ocurrió antes de salir del dueño

### Scenario: Paginado
- **Given** una sesión de 5 MiB
- **When** ejecuto `cflk transcript <job> --json`
- **Then** llega en varias páginas, ninguna mayor que `wire.MaxBody`, sin entradas repetidas ni perdidas

### Scenario: Seguir un Job en curso
- **Given** un Job `running`
- **When** ejecuto `cflk transcript <job> --follow` y el agente responde
- **Then** la respuesta aparece en menos de 2 s; una línea a medio escribir aparece cuando se completa, y cortar el cliente no cambia el Job

### Scenario: Formato desconocido
- **Given** una línea de un tipo que el adapter no conoce
- **When** se pide el transcript
- **Then** sale como `other` con su tipo, sin texto inventado

### Scenario: Tools
- **Given** el fixture con tool calls
- **When** ejecuto `cflk transcript <job> --tools`
- **Then** el recuento por tool y los errores coinciden con el fixture

### Scenario: Cuerpo hostil
- **Given** un peer que responde una página mayor que `MaxBody`, una entrada que no es JSON o un `next` menor que `after`
- **When** el cliente lo lee
- **Then** lo rechaza como error de protocolo y no imprime nada de esa página

## Notas técnicas / riesgos

- **Protocolo:** `transcript` es de la 0.8 y añade el campo `after` a la cabecera, que solo esa op admite (`checkPresent`, `internal/peer/wire/wire.go:188-200`).
- **La redacción es tosca:** `redact.Text` solo quita palabras con `@` y URLs con query o fragmento (`internal/support/redact/redact.go:16-17`), y el paquete avisa de que es defensa en profundidad (`:1-4`). Un peer no conoce los secretos del usuario, así que un token pegado en la conversación sale tal cual. Quien puede pedir el transcript ya puede hacer `ssh` al peer y leer la sesión ([p2p-peers](p2p-peers.md)): no es una frontera nueva, pero la salida lo advierte la primera vez.
- Los formatos de sesión no son públicos. La normalización vive junto al lector de [usage-attribution](usage-attribution.md) y comparte sus fixtures.

## Referencias

- [usage-attribution](usage-attribution.md), [p2p-peers](p2p-peers.md), [peer-versions](peer-versions.md)
- [agentlytics](https://github.com/f/agentlytics) (referencia de producto, no de código)
