---
codename: codeflock
title: Panel de uso en el tui
type: task
status: draft
priority: P1
size: S
issue: null
prs: []
related_issues: []
sub_issues: []
depends_on: [usage-attribution, provider-openrouter-google-harness-quota]
supersedes: []
related_specs: [provider-anthropic-openai, run-insights]
created: 2026-10-10
updated: 2026-12-15
---

# Panel de uso en el tui

## Contexto / problema

`cflk tui` enseña la lista de Jobs de la flota y la pantalla del seleccionado, y relee las dos cada 3 s (`DefaultInterval`, `internal/tui/tui.go:26-27`; `tick`, `internal/tui/model.go:77-79`, `:133-138`). La cabecera dice cuántos Jobs hay, cuántos esperan y cuántos peers no contestan (`internal/tui/view.go:45-61`), y el detalle, el estado, el peer y la gen (`internal/tui/view.go:132-150`). No dice cuánta cuota queda ni cuánto ha gastado un Job. La vista Models del Controller dependía de vistas que ya no existen. v0.8 añade dos datos al tui actual, sin vistas nuevas.

## Scope

**Entra:**
- **Segundo refresco, lento:** cada 60 s, aparte del de 3 s, pide la cuota de los peers (op `quota`, [provider-openrouter-google-harness-quota](provider-openrouter-google-harness-quota.md)) y el uso del Job seleccionado (op `usage`, [usage-attribution](usage-attribution.md)). El uso se pide también al cambiar de selección.
  - Como la lista (`listing`/`relist`, `internal/tui/model.go:51-55`), solo una petición de cada tipo en vuelo; una respuesta de un Job que ya no está seleccionado se descarta.
  - Un fallo no toca la lista ni la pantalla: el dato sale `?` con el motivo en el detalle.
- **Cabecera:** una tira de cuota por peer con Codex, por ejemplo `omarch01 codex 42%`, la ventana más llena y en color de aviso desde el 80 %. Una observación de más de una hora sale atenuada con su edad. Si no cabe en el ancho, se recorta como el resto (`internal/tui/view.go:40`).
- **Detalle:** una fila `tokens` bajo la cabecera del Job: total y modelos, o `no observable (<motivo>)`. Nunca 0 en lugar de «no observable».
- La interfaz `Jobs` del tui (`internal/tui/tui.go:17-24`) gana `Quota` y `Usage`. `cmd/cflk/tui.go` las compone con las mismas llamadas que `cflk peers` y `cflk show`.

**No entra:**
- Una vista Models, el estado de los providers o el uso de la organización: son de `cflk models` ([provider-anthropic-openai](provider-anthropic-openai.md)), que consulta la red en cada llamada.
- El transcript en el tui ([run-insights](run-insights.md)).
- Configurar los intervalos.

**PRs:** uno (8.6).

## Criterios de aceptación

### Scenario: Cuota en la cabecera
- **Given** dos peers con Codex, uno al 85 % en su ventana de 5 h, y uno con solo Claude
- **When** abro el tui
- **Then** la cabecera enseña los dos de Codex, el del 85 % en color de aviso; el de Claude no aparece

### Scenario: Tokens del seleccionado
- **Given** un Job de Claude con uso observable y otro sin sesión
- **When** selecciono uno y luego el otro
- **Then** el primero enseña sus tokens por modelo y el segundo `no observable` con el motivo

### Scenario: Respuesta tardía
- **Given** una petición de uso lenta del Job A
- **When** selecciono B antes de que llegue
- **Then** el detalle de B nunca enseña los tokens de A

### Scenario: El refresco lento no frena el rápido
- **Given** un peer que tarda 30 s en contestar `quota`
- **When** el tui está abierto
- **Then** la lista y la pantalla siguen refrescándose cada 3 s

### Scenario: Observación vieja
- **Given** una cuota observada hace 3 h
- **When** se dibuja la cabecera
- **Then** sale atenuada con su edad, no como actual

## Notas técnicas / riesgos

- Los tests son de modelo y de vista con `Jobs` falsos, como los de `internal/tui/tui_test.go`, y un reloj inyectado que añade este PR para la edad de la cuota. Nada de red.
- Los textos que vienen de un peer (modelos, motivos) se limpian con `clean` (`internal/tui/view.go:203`) antes de dibujarse.

## Referencias

- [usage-attribution](usage-attribution.md), [provider-openrouter-google-harness-quota](provider-openrouter-google-harness-quota.md)
