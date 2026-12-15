---
codename: codeflock
title: cflk models — estado y uso de Anthropic y OpenAI
type: task
status: draft
priority: P1
size: S
issue: null
prs: []
related_issues: []
sub_issues: []
depends_on: [p2p-peers]
supersedes: []
related_specs: [provider-openrouter-google-harness-quota, usage-attribution, models-tui, mcp-server]
created: 2026-10-10
updated: 2026-12-15
---

# cflk models — estado y uso de Anthropic y OpenAI

## Contexto / problema

Cuando los Jobs fallan o van lentos no se sabe si es el agente o el provider. Tampoco se ve, para quien paga por API, cuánto gasta la organización. En la versión del Controller esto era un sondeo periódico guardado en `provider_usage_snapshots`. En la red de peers no hay dónde guardarlo ni nadie que sondee. Ningún código de hoy consulta un provider: `cflk models` no existe (los comandos se registran en `internal/cli/root.go:177-179` e `internal/cli/jobs.go:342`).

v0.8 lo hace en el momento, en la máquina que pregunta, sin guardar nada y sin hablar con otros peers.

## Scope

**Entra:**
- **`cflk models [status] [--since 7d] [--json]`**, local:
  - **Estado:** la página pública de estado de Anthropic y la de OpenAI (formato Statuspage, `/api/v2/summary.json`). Por provider: `operational`, `degraded`, `outage` o `unknown`, con las incidencias abiertas (título y enlace) y los componentes que no están operativos.
  - **Uso de la organización**, solo con `cflk models`: la API de uso y coste de Anthropic y la de OpenAI, si hay una admin key en el entorno (`ANTHROPIC_ADMIN_KEY`, `OPENAI_ADMIN_KEY`, nombres que fija esta spec). Tokens por modelo y coste en dólares de `--since`. Sin key, `unsupported (sin admin key)`, nunca 0.
  - `cflk models status` consulta solo el estado y no mira las keys.
- **Las keys solo se leen del entorno.** No se guardan en disco ni en la configuración, no aparecen en la salida ni en los errores (`redact.Secrets`, `internal/support/redact/redact.go:27-36`), no viajan a otros peers y solo se envían al host de la API de su provider por HTTPS.
- **Fuentes separadas:** el uso de la organización es lo que dice el provider y va en su propia sección, sin sumarse a los tokens por Job de [usage-attribution](usage-attribution.md), que miden otra cosa.
- **Tiempos:** cada fuente con un timeout de 5 s, en paralelo. Una que falla sale `unknown` con el motivo y no tapa a las demás. El comando acaba con 0 si al menos el estado de uno de los dos se pudo leer.
- **Lo que llega de fuera se acota:** respuestas de 1 MiB como mucho, textos recortados e impresos con `printable` (`internal/cli/root.go:156-163`). Un enlace solo se enseña si es `https`.
- MCP: `models_status` (perfil read), solo el estado y sin keys.

**No entra:**
- Guardar historia de estado o de uso, o avisar de cambios.
- Uso de suscripciones (Claude Pro/Max, ChatGPT): no hay API. La cuota que el harness ve es de [provider-openrouter-google-harness-quota](provider-openrouter-google-harness-quota.md).
- OpenRouter y Google («Después»).
- Consultar desde otros peers: no hay op nueva.

**PRs:** uno (8.3), junto con la cuota ([provider-openrouter-google-harness-quota](provider-openrouter-google-harness-quota.md)).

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
- **Then** veo los tokens y el coste por modelo de Anthropic, y OpenAI `unsupported`

### Scenario: La key no se filtra
- **Given** una admin key y un provider que responde 401 con la key en el cuerpo
- **When** ejecuto `cflk models` y `cflk models --json`
- **Then** el error no contiene la key, y no queda ningún fichero nuevo bajo `~/.config/cflk` ni `~/.local/state/cflk`

### Scenario: Un provider caído
- **Given** la página de estado de OpenAI sin responder
- **When** ejecuto `cflk models status`
- **Then** en 5 s veo Anthropic con su estado y OpenAI `unknown` con el motivo

### Scenario: Respuesta hostil
- **Given** una página de estado de 5 MiB, o con secuencias de escape en los títulos
- **When** ejecuto `cflk models status`
- **Then** la primera sale `unknown` y la segunda se imprime sin caracteres de control

## Notas técnicas / riesgos

- Los endpoints exactos de uso de cada provider se fijan en el PR contra su documentación. La de Anthropic marca la API de uso y coste original como legacy frente a la Usage and Cost Analytics API.
- Por comprobar en el PR: que la página de estado de OpenAI sigue sirviendo el formato Statuspage. Si no, OpenAI sale `unknown` hasta adaptarlo.
- Los tests usan servidores HTTP de prueba con fixtures de las respuestas reales. Ningún test llama a la red.

## Referencias

- [usage-attribution](usage-attribution.md), [provider-openrouter-google-harness-quota](provider-openrouter-google-harness-quota.md), [mcp-server](mcp-server.md)
