---
codename: codeflock
title: cflk models — estado y uso de Anthropic y OpenAI
type: task
status: shipped
priority: P1
size: M
issue: null
prs: [265, 267]
related_issues: []
sub_issues: []
depends_on: [p2p-peers]
supersedes: []
related_specs: [provider-openrouter-google-harness-quota, usage-attribution, models-tui, mcp-server, evaluators]
created: 2026-10-10
updated: 2026-12-20
---

# cflk models — estado y uso de Anthropic y OpenAI

## Contexto / problema

Cuando los Jobs fallan o van lentos no se sabe si es el agente o el provider. Tampoco se ve, para quien paga por API, cuánto gasta la organización. En la versión del Controller esto era un sondeo periódico guardado en `provider_usage_snapshots`. En la red de peers no hay dónde guardarlo ni nadie que sondee. Ningún código de hoy consulta un provider: `cflk models` no existe (los comandos se registran en `internal/cli/root.go:177-179` e `internal/cli/jobs.go:342`).

v0.8 lo hace en el momento, en la máquina que pregunta, sin guardar nada y sin hablar con otros peers.

## Confianza

Una admin key de organización vale más que cualquier credencial que un agente necesite.
- **Puede llegar a los agentes.** El wrapper hereda el entorno de quien lanza (`internal/worker/execwrap/wrapper.go:180`) y solo quita las variables de sesión de agentes (`agentSessionEnv`, `internal/peer/runner/wrapper.go:14-41`). Esa lista deja fuera a propósito las credenciales (`:12-13`), así que una key exportada en el shell llegaría al agente.
- **La redacción no basta:** `redact.Secrets` solo quita la cadena exacta, y solo si tiene 8 bytes o más (`internal/support/redact/redact.go:27-36`).

## Scope

**Entra:**
- **`cflk models status [--json]` (8.3b)**, local y sin credenciales:
  - La página pública de estado de Anthropic y la de OpenAI, en formato Statuspage (`/api/v2/summary.json`).
  - Por provider: `operational`, `degraded`, `outage` o `unknown`, con las incidencias abiertas (título y enlace) y los componentes que no están operativos.
  - MCP: `models_status` (perfil read).
- **`cflk models [--since 7d] [--json]` (8.3c):** el estado y además el uso de la organización.
  - Solo si hay una admin key en el entorno (`ANTHROPIC_ADMIN_KEY`, `OPENAI_ADMIN_KEY`, nombres que fija esta spec), con la API de uso y coste de cada provider.
  - Tokens por modelo y coste de `--since`. Sin key, `unsupported (sin admin key)`, nunca 0.
  - MCP no ofrece el uso de la organización.
- **Las keys no llegan a los agentes (8.3c):** `ANTHROPIC_ADMIN_KEY` y `OPENAI_ADMIN_KEY` entran en lo que borra `ScrubAgentSession` (`internal/peer/runner/wrapper.go:43-48`), en una lista propia junto a `agentSessionEnv`. Eso cubre cada lanzamiento de un harness (`RunWrapper`, `:53-56`) y los evals ([evaluators](evaluators.md) usan la misma función).
- **Uso de las keys:**
  - Solo se leen del entorno. No se guardan en disco ni en la configuración, y no viajan a otros peers.
  - Solo se envían a un origen fijo de cada provider, por HTTPS.
  - Una petición con credenciales no sigue redirecciones: una redirección es un error.
  - Nunca se imprime el cuerpo de una respuesta de error: solo el código HTTP y un mensaje propio. `redact.Secrets` sigue como defensa en profundidad.
- **Fuentes separadas:** el uso de la organización es lo que dice el provider y va en su propia sección, sin sumarse a los tokens por Job de [usage-attribution](usage-attribution.md), que miden otra cosa.
- **Tiempos:** cada fuente con un timeout de 5 s, en paralelo. Una que falla sale `unknown` con el motivo y no tapa a las demás. El comando acaba con 0 si al menos el estado de uno de los dos se pudo leer.
- **Lo que llega de fuera se acota:** respuestas de 1 MiB como mucho, textos recortados e impresos con `printable` (`internal/cli/root.go:156-163`). Un enlace solo se enseña si es `https`.

**No entra:**
- Guardar historia de estado o de uso, o avisar de cambios.
- Uso de suscripciones (Claude Pro/Max, ChatGPT): no hay API. La cuota que ve el harness es de [provider-openrouter-google-harness-quota](provider-openrouter-google-harness-quota.md).
- OpenRouter y Google («Después»).
- Consultar desde otros peers: no hay op nueva.

**PRs:** dos.
- 8.3b: `cflk models status` y `models_status`.
- 8.3c: el uso autenticado de la organización y la limpieza de las keys en los lanzamientos.

## Criterios de aceptación

### Scenario: Estado sin keys
- **Given** un entorno sin admin keys y los dos providers operativos (servidor de prueba)
- **When** ejecuto `cflk models`
- **Then** veo los dos `operational` y el uso de cada uno `unsupported (sin admin key)`, sin ningún 0

### Scenario: Incidencia
- **Given** una página de estado con una incidencia abierta y un componente degradado
- **When** ejecuto `cflk models status`
- **Then** ese provider sale `degraded` con el título y el enlace de la incidencia

### Scenario: Uso con admin key
- **Given** `ANTHROPIC_ADMIN_KEY` en el entorno y un servidor de prueba con uso de dos modelos
- **When** ejecuto `cflk models --since 7d --json`
- **Then** veo los tokens y el coste de Anthropic, y OpenAI `unsupported`

### Scenario: La key no llega al agente
- **Given** las dos admin keys exportadas en el shell que lanza el Job y en el entorno del servidor tmux
- **When** se lanza un Job, y también un eval, a través de tmux
- **Then** el entorno del proceso del harness no tiene ninguna de las dos

### Scenario: La key no se filtra
- **Given** una admin key y un provider que responde 401 con la key en el cuerpo, o un 302 a otro host
- **When** ejecuto `cflk models` y `cflk models --json`
- **Then** el error dice el código y no contiene ni el cuerpo ni la key, la redirección no se sigue, y no queda ningún fichero nuevo bajo `~/.config/cflk` ni `~/.local/state/cflk`

### Scenario: Un provider caído
- **Given** la página de estado de OpenAI sin responder
- **When** ejecuto `cflk models status`
- **Then** en 5 s veo Anthropic con su estado y OpenAI `unknown` con el motivo

### Scenario: Respuesta hostil
- **Given** una página de estado de 5 MiB, o con secuencias de escape en los títulos
- **When** ejecuto `cflk models status`
- **Then** la primera sale `unknown` y la segunda se imprime sin caracteres de control

## Notas técnicas / riesgos

- **Verificado en 8.3b con las páginas reales (fixtures en `internal/providers/status/testdata/`):**
  - las dos sirven el formato Statuspage (`page`, `status.indicator`, `components[].status`, `incidents[]`);
  - la de Anthropic se sirve en `status.claude.com`: `status.anthropic.com` responde con un 301 a ella, y el cliente pide directamente la nueva;
  - las incidencias de OpenAI no traen `shortlink`: el enlace de una incidencia es su `shortlink` si es `https`, y si no, el `page.url` del provider.
- **Verificado en 8.3c, antes del código (documentación oficial, 2026-12-15; fixtures de `internal/providers/usage/testdata/` hechas a mano):**
  - Anthropic: la Usage and Cost Analytics API (`GET /v1/organizations/analytics/usage` y `/cost`, con `group_by[]=model`), no la legacy `usage_report`/`cost_report`. Pide `x-api-key`, `anthropic-version` y la cabecera beta `anthropic-beta: analytics-usage-cost-2026-08-24`. Un rango de 31 días como mucho por petición; pagina con `has_more`/`next_page` (parámetro `page`). Las filas traen tokens por modelo (`uncached_input_tokens`, `cache_creation`, `cache_read_input_tokens`, `output_tokens`) y el coste **por modelo**, en centavos como cadena con seis decimales (`"41280.000000"` son 412,80 USD).
  - OpenAI: `GET /v1/organization/usage/completions` con `group_by=model` da los tokens por modelo (`input_tokens` incluye los cacheados). `GET /v1/organization/costs` agrupa por `line_item`, `project_id`… pero no por modelo: el coste de OpenAI se enseña solo en total y no se reparte entre modelos.
  - `--since` admite como mucho 31 días (el tope de Anthropic) y se rechaza con `CF_INVALID_REQUEST` por encima; no se parte en varias peticiones.
- Los tests usan servidores HTTP de prueba con esas fixtures. Ningún test llama a la red.

## Referencias

- [usage-attribution](usage-attribution.md), [provider-openrouter-google-harness-quota](provider-openrouter-google-harness-quota.md), [mcp-server](mcp-server.md), [evaluators](evaluators.md)
