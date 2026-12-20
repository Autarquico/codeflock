---
codename: codeflock
title: Panel de uso en el tui
type: task
status: shipped
priority: P1
size: S
issue: null
prs: [271]
related_issues: []
sub_issues: []
depends_on: [usage-attribution, provider-openrouter-google-harness-quota]
supersedes: []
related_specs: [provider-anthropic-openai, run-insights]
created: 2026-10-10
updated: 2026-12-20
---

# Panel de uso en el tui

## Contexto / problema

`cflk tui` enseña la lista de Jobs de la flota y la pantalla del seleccionado, y relee las dos cada 3 s (`DefaultInterval`, `internal/tui/tui.go:26-27`; `tick`, `internal/tui/model.go:77-79`, `:133-138`). La cabecera dice cuántos Jobs hay, cuántos esperan y cuántos peers no contestan (`internal/tui/view.go:45-61`), y el detalle, el estado, el peer y la gen (`internal/tui/view.go:132-150`). No dice cuánta cuota queda ni cuánto ha gastado un Job. La vista Models del Controller dependía de vistas que ya no existen. v0.8 añade dos datos al tui actual, sin vistas nuevas.

## Scope

**Entra:**
- **Segundo refresco, lento:** cada 60 s, aparte del de 3 s, pide la cuota de los peers (op `quota`, [provider-openrouter-google-harness-quota](provider-openrouter-google-harness-quota.md)) y el uso del Job seleccionado (op `usage`, [usage-attribution](usage-attribution.md)). El uso se pide también al cambiar de selección.
  - **El uso sigue a la selección,** como la pantalla (`screenSeq`, `internal/tui/model.go:93-106`, `:147-148`). Cada petición lleva un número de secuencia y el peer, el Job y la gen que pidió; solo se aplica la respuesta de la última, y solo si coincide con el Job seleccionado. Una selección nueva pide enseguida aunque haya otra en vuelo, y la respuesta vieja se descarta.
  - La cuota, como la lista (`listing`/`relist`, `internal/tui/model.go:51-55`): una petición en vuelo y, si se pide otra, una más al acabar.
  - Un fallo no toca la lista ni la pantalla: el dato sale `?` con el motivo en el detalle.
- **Cabecera:** una tira de cuota por peer con Codex, por ejemplo `omarch01 codex 42%`. Usa las reglas de presentación de [la cuota](provider-openrouter-google-harness-quota.md): la ventana más llena de las no reiniciadas y `vieja` a partir de 1 h, que aquí sale atenuada con su edad. Desde el 80 %, en color de aviso. Si no cabe en el ancho, se recorta como el resto (`internal/tui/view.go:40`).
- **Detalle:** una fila `tokens` bajo la cabecera del Job: total y modelos, `no observable (<motivo>)` o `error (<motivo>)`. Nunca 0 en lugar de «no observable».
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
- **When** selecciono B y vuelvo a A antes de que llegue
- **Then** B nunca enseña los tokens de A, B recibe los suyos aunque la de A siguiera en vuelo, y A enseña los de la última petición

### Scenario: El refresco lento no frena el rápido
- **Given** un peer que tarda 30 s en contestar `quota`
- **When** el tui está abierto
- **Then** la lista y la pantalla siguen refrescándose cada 3 s

### Scenario: Observación vieja
- **Given** una cuota observada hace 3 h, y otra con su ventana más llena ya reiniciada
- **When** se dibuja la cabecera
- **Then** la primera sale atenuada con su edad, y la segunda enseña la ventana siguiente, como `cflk peers`

## Notas técnicas / riesgos

- Los tests son de modelo y de vista con `Jobs` falsos, como los de `internal/tui/tui_test.go`, y un reloj inyectado que añade este PR para la edad de la cuota. Nada de red.
- Los textos que vienen de un peer (modelos, motivos) se limpian con `clean` (`internal/tui/view.go:203`) antes de dibujarse.

## Referencias

- [usage-attribution](usage-attribution.md), [provider-openrouter-google-harness-quota](provider-openrouter-google-harness-quota.md)
