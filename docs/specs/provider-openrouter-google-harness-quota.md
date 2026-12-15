---
codename: codeflock
title: Cuota del harness por peer
type: task
status: draft
priority: P1
size: S
issue: null
prs: []
related_issues: []
sub_issues: []
depends_on: [usage-attribution, peer-versions]
supersedes: []
related_specs: [provider-anthropic-openai, models-tui, p2p-peers]
created: 2026-10-10
updated: 2026-12-15
---

# Cuota del harness por peer

## Contexto / problema

Antes de lanzar un Job con `--on` no se sabe qué peer está cerca del límite de su suscripción. Codex escribe en su rollout los `rate_limits` de la cuenta junto a cada `token_count`, y el rollout vive en el `CODEX_HOME` de la máquina (`internal/peer/runner/codex.go:51-57`), bajo `sessions/YYYY/MM/DD/` (`internal/adapters/harness/codex/session.go:27-30`, `:71-90`). Ningún código lee hoy esos campos: no aparecen en el árbol ni en las fixtures. Claude Code no escribe nada parecido en su sesión.

v0.8 enseña la última cuota observada de cada peer en `cflk peers`. OpenRouter y Google, que la versión del Controller incluía, pasan a «Después».

## Scope

**Entra:**
- **Op `quota {}`** en cada peer, sin Job:
  - **Codex:** recorre los rollouts de su `CODEX_HOME` del más nuevo al más viejo, por la hora del nombre, y se queda con el último `token_count` que trae `rate_limits`. Lo extrae el lector de [usage-attribution](usage-attribution.md) (8.1).
  - Lee como mucho los 20 rollouts más nuevos y el último MiB de cada uno. Si no encuentra nada, `unknown`.
  - Responde por harness `{harness, status, source: "harness", windows: [{used_percent, window_minutes, resets_at}], observed_at}`, con `observed_at` la marca de tiempo de la línea que leyó. `status` es `ok`, `unknown` o `unsupported`.
  - **Claude:** `unsupported`, salvo que el PR encuentre una fuente local documentada de Claude Code. No se llama a ninguna API ni se lee el login.
  - Límites en el decodificador: 8 harnesses, 4 ventanas por harness, porcentajes entre 0 y 100 (un valor mayor se recorta a 100 y se marca), fechas RFC 3339.
- **`cflk peers`:** columna `QUOTA` (`internal/cli/jobs.go:372-387`), por ejemplo `codex 42%/5h 71%/7d · hace 3 min`. Un peer que no contesta, `-`; Claude, `unsupported`. `--json` añade `quota` a cada peer (`PeerView`, `internal/cli/jobs.go:85-97`).
- **La edad siempre se ve:** una observación vieja se enseña con su edad y no se esconde ni se da por buena. Si `resets_at` ya pasó, la ventana sale `reiniciada` sin porcentaje.
- MCP: `peers_quota` (perfil read), con el mismo objeto.

**No entra:**
- OpenRouter y Google («Después» en la [hoja de ruta](../ROADMAP.md)).
- Elegir peer por cuota en `run --on any`.
- Pedir la cuota a la API del provider o lanzar el harness para refrescarla: solo se lee lo que ya escribió.

**PRs:** uno (8.3), junto con `cflk models` ([provider-anthropic-openai](provider-anthropic-openai.md)).

## Criterios de aceptación

### Scenario: Cuota de Codex
- **Given** un peer con rollouts reales, el más nuevo con `rate_limits`
- **When** ejecuto `cflk peers`
- **Then** veo el porcentaje de cada ventana y la edad de la observación, con fuente `harness`

### Scenario: Rollout reciente sin cuota
- **Given** un rollout más nuevo sin `token_count` y uno anterior con `rate_limits`
- **When** se pide la cuota
- **Then** sale la del anterior, con su `observed_at`

### Scenario: Claude
- **Given** un peer con solo Claude
- **When** ejecuto `cflk peers`
- **Then** su cuota es `unsupported`, nunca 0 %

### Scenario: Sin rollouts
- **Given** un peer con Codex que nunca ha corrido
- **When** se pide la cuota
- **Then** sale `unknown`, no 0 %

### Scenario: Respuesta fuera de límites
- **Given** un peer que responde 9 harnesses o una fecha que no es RFC 3339
- **When** se decodifica
- **Then** se rechaza como error de protocolo y el peer sale con cuota `unknown` y el motivo

### Scenario: Otra versión
- **Given** un peer de otra minor
- **When** ejecuto `cflk peers`
- **Then** sale como en [peer-versions](peer-versions.md), sin cuota

## Notas técnicas / riesgos

- **Protocolo:** `quota` es de la 0.8. `hello` no la lleva: [peer-versions](peer-versions.md) lo congela.
- Los nombres exactos de los campos de `rate_limits` los fijan las fixtures reales de 8.1. Un formato que no se reconoce da `unknown (formato desconocido)`.
- La cuota es de la cuenta, no del peer: dos peers con la misma cuenta enseñan lo mismo, cada uno con la edad de su observación.
- La lectura no toma ningún candado de Job ni cambia nada en disco.

## Referencias

- [usage-attribution](usage-attribution.md), [peer-versions](peer-versions.md)
