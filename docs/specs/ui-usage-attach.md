---
codename: codeflock
title: Uso y cuota del tui en tabla con barras; máquina y estado en el attach
type: task
status: active
priority: P2
size: M
issue: 314
prs: [315]
related_issues: [314, 309]
sub_issues: []
depends_on: [claude-plan-quota]
supersedes: []
related_specs: [claude-plan-quota, models-tui, p2p-peers]
created: 2026-12-22
updated: 2026-12-22
---

# Uso y cuota del tui en tabla con barras; máquina y estado en el attach

## Contexto / problema

- **La cuota en el tui.** El tui enseña la cuota en una sola línea de la cabecera y solo la de Codex: `quotaEntries` hace una entrada por peer con Codex y `codexQuota` solo busca `codex` (`internal/tui/view.go:78-165`). La cuota de Claude de la 0.9 (#313) no sale.
- **El uso del Job.** Es una lista de etiquetas y tokens (`internal/tui/view.go:272`).
- **El attach.** Al entrar en un Job solo se ve la barra verde por defecto de tmux: todo corre con `-f /dev/null` (`internal/adapters/runtime/tmux/tmux.go:417`) y nada pone `status`. No se sabe en qué máquina corre el Job, si vino de otra ni en qué estado está.

Esta spec recoge también las mejoras pequeñas que quedaron de #313: los minors de la revisión interna, los huecos de tests de la revisión de codex y los restos de la beta.2 del ROADMAP.

## Propuesta

### A. Cuota y uso en tabla con barras

- **Panel de cuota.** Va entre la cabecera y la lista de Jobs, con una fila por peer y harness, Claude Code y Codex.
  - Cada ventana es una barra de porcentaje con su etiqueta y su cifra (`5h ████░░░░  36%`), la más llena primero. Una ventana ya reiniciada sale en tenue como `reiniciada`.
  - La edad de la observación va al final de la fila. Una observación de hace más de una hora sale en tenue, con `vieja`.
  - Una cuota `unknown` sale como `?` con su motivo; una `unsupported`, con su motivo si lo tiene.
  - Desde el 80 % la fila va en el color de aviso.
  - **Orden y precedencia.** Es la de hoy (`internal/tui/view.go:83-118`): aviso, actual, vieja, sin cifra, y dentro de cada grupo la más llena primero.
    - Una observación vieja va en tenue aunque pase del 80 %.
    - Una ventana reiniciada no cuenta para el aviso.
    - Una cuota `ok` sin ventanas cuenta como sin cifra.
  - **Sitio.** Las filas se ordenan antes de recortar. Si no caben todas, la última dice `+N más`.
  - **Tamaño.** El panel sale solo con al menos 60 columnas y 16 filas, y solo después de reservar 3 filas a la lista y 6 al detalle. Ocupa como mucho un cuarto del cuerpo, con un mínimo de 2 filas.
  - **Sin panel.** La cabecera vuelve a la línea de hoy, que conserva la cuota más llena con su aviso, ahora de cualquier harness.
  - **Ancho.** Los motivos largos y los nombres de peer se cortan con `…` para que las barras quepan.
  - **Estrecho.** La edad pierde `hace` y la barra se pega a su etiqueta; si aún no caben, sobran las ventanas menos llenas y la fila dice `+N`. En la cabecera se corta el nombre del peer, nunca la cifra.
  - **Si falla el refresco.** Se ve `quota ?`, y nunca la lectura anterior como actual.
  - **Problemas en el detalle.** Hablan del harness del Job seleccionado.
- **Uso del Job.** El del Job seleccionado pasa a una tabla: una fila por modelo, más el total, con las columnas input, output, cache read y cache write.
  - Una columna que el harness no da sale como `-`.
  - La barra de cada modelo es su suma de tokens conocidos sobre la suma de todos los modelos. Con un total de 0 no hay barras.
  - Se pasa a la vista compacta (solo el total, como hoy) cuando la tabla no cabe en el alto o en el ancho medidos antes de pintarla.
  - Cargando, error y `no observable` siguen como hoy.
- **Barras.** Son de caracteres (`█` y `░`), sin dependencias nuevas, y su ancho se adapta a la terminal.
- **Fuente única.** Las cifras, las etiquetas y las edades salen de los mismos helpers que `cflk peers` (`internal/cli/quota.go`). Son una representación estructurada: etiqueta, porcentaje truncado como `percent()`, valor y reiniciada. `cflk peers` y el tui la consumen, y el tui nunca vuelve a formatear el `float64`.

### B. Segunda línea de estado en el attach

- **Qué se ve.** Al entrar en un Job, por `cflk attach`, por ssh o desde el tui, tmux enseña debajo de su barra una segunda línea:

  `cflk <job> · <máquina> <- <origen> · <harness> · <estado>`

  - La máquina es el peer donde corre el Job.
  - El origen es el peer de antes en su historial, y solo sale si el Job se movió (`omarch02 <- mac-mini`).
  - El estado es `running` o `waiting`. tmux lo vuelve a leer cada 5 s (`status-interval 5`), y como `#()` es asíncrono un cambio se ve en 10 s como mucho. El primer pintado puede salir vacío.
- **Dónde se pone.** Afecta solo a la sesión de ese Job (`set-option -t =<sesión>`), no a todo el servidor tmux. Se pone en cada attach, porque el Job puede haberse movido.
  - La primera línea de la sesión copia `status-format[0]` global, para que no quede vacía.
  - Se ponen primero los formatos y el intervalo, y `status 2` al final.
  - Si falla un paso, se deshace lo puesto en la sesión (`set-option -u`, sobre `status-format` entero, porque quitar solo sus elementos deja la primera línea vacía) y el attach sigue igual: la línea es informativa.
- **Seguridad: dos contextos de escape.**
  - **El texto** (job, máquina, origen, harness) pierde los caracteres de control y escapa `#` como `##`, para que tmux no lo lea como formato (`#{…}`, `#[…]`, `#(…)`), y `%` como `%%`, porque la línea pasa por strftime. Un `;` final viaja como `\;`, para que el parser de comandos de tmux no lo descarte.
  - **El comando** es fijo, `[ -e <ruta> ] && echo waiting || echo running`. Solo se usa si la ruta del marcador `waiting` es absoluta y tiene únicamente `[A-Za-z0-9/._-]`; si no, la línea sale sin estado. Así la ruta no lleva nada que tmux o el shell interpreten.
  - Los ids van por `ValidID` y los nombres por `wire.ValidName`; un nombre que no pasa se omite.
- **Origen.** Es `History[len-2].Peer` cuando hay al menos dos entradas y se distingue sin mayúsculas del peer actual. Si no, no hay origen.

### C. Mejoras pequeñas

- **Minors de #313:**
  - `unknownPlan` sin duplicar.
  - Claude y Codex resuelven igual la URL vacía y el Fetcher nil.
  - Los tests llevan el nombre de su scenario, y fuera los repetidos.
  - Un fallo al construir la petición tiene su propio motivo, `petición inválida`.
  - Fuera el test del doctor que no puede fallar.
- **Textos:**
  - Solo para Claude: `configuración inválida: [quota] claude_api` si la clave no es booleana, y `configuración inválida: config.toml` si el fichero no se lee. Codex sigue con sus rollouts en los dos casos, como pide [claude-plan-quota](claude-plan-quota.md).
  - `unsupported (desactivado en este peer)` enseña su motivo en `cflk peers`.
  - `sin token` pasa a `sin login de Claude (claude /login)`.
- **Tests que faltaban:**
  - las dos claves `[quota]` combinadas;
  - el doctor por el comando completo;
  - dos consultas a la vez sobre la misma caché;
  - endpoints con tiempos distintos;
  - 1,5 s sobre el plazo de 2 s.
- **Restos de la beta.2:**
  - `cflk clean --orphans`, sin Job, borra los `jobs/<id>.start` sin `job.json`. Coge cada lock sin esperar, con un `flock.TryLock` nuevo que no crea el fichero y comprueba el inode como `Lock`. Con el lock cogido, comprueba que no hay `job.json` y borra solo ante `ENOENT`.
  - Los nombres de peer de los registros viejos (`Peer`, `History[].Peer`, `Move.To`, `MovedTo.Peer`) se leen en minúsculas al cargar `job.json`, sin reescribir el fichero.
- **Docs:** la guía dice que un Codex con las credenciales solo en el llavero sale de sus rollouts.

## Scenarios

### Scenario: Cuota de los dos harnesses en una tabla
- **Given** un peer `mac` con Claude al 36 % en 7 d y Codex al 85 % en 5 h y al 12 % en 7 d, en una terminal de 80×24
- **When** abro `cflk tui`
- **Then** veo una fila `mac  codex` con `5h` al 85 % en color de aviso y `7d` al 12 %, y otra `mac  claude` con `7d` al 36 %, cada ventana con su barra; la de Codex va primero

### Scenario: Cuota sin cifra
- **Given** un peer cuya Claude es `unknown` por `sin login de Claude (claude /login)` y otro con Claude `unsupported` por `desactivado en este peer`
- **When** abro el tui
- **Then** la primera fila dice `?` con ese motivo, la segunda `unsupported` con el suyo, las dos en tenue y después de las que tienen cifra

### Scenario: Más cuotas de las que caben
- **Given** 8 peers con Claude y Codex en 80×24
- **When** abro el tui
- **Then** el panel enseña las más urgentes según el orden y la última fila dice `+N más`; ninguna línea pasa de 80 columnas y el alto total es 24

### Scenario: Terminal estrecha
- **Given** la flota del primer scenario en una terminal de 40×12
- **When** abro el tui
- **Then** no hay panel; la cabecera enseña la cuota más llena, como hoy (`mac 85%`), y ninguna línea pasa de 40 columnas

### Scenario: Uso del Job en tabla
- **Given** un Job de Claude con dos modelos, `opus` con input 6.000, output 3.000 y cache sin dato, y `haiku` con input 1.000 y el resto sin dato, en 80×24
- **When** lo selecciono en el tui
- **Then** el detalle tiene una fila por modelo y una de total con las columnas input, output, cache read y cache write, `-` donde no hay dato, y la barra de `opus` al 90 %; a 40×12 solo se ve el total

### Scenario: Attach a un Job que no se movió
- **Given** un Job `job-abcdefghij` de Claude creado en `omarch02`, en `running`, en un servidor tmux real
- **When** se pone su línea de estado
- **Then** la sesión tiene `status 2`, `status-format[0]` igual al global (sin él tmux deja la primera línea vacía: comprobado con tmux 3.8), y `status-format[1]` dice `cflk job-abcdefghij · omarch02 · claude · ` seguido del comando de estado; las opciones globales y las de otra sesión no cambian, y un segundo attach deja lo mismo
- **And** el comando de estado, ejecutado con `sh -c`, imprime `running` sin el marcador y `waiting` con él (tmux no ejecuta `#()` en `display-message` sin un cliente, así que el texto y el comando se prueban por separado)

### Scenario: Attach a un Job movido, por ssh
- **Given** un Job creado en `mac-mini` y movido a `omarch02` (historial `mac-mini`, `omarch02`)
- **When** hago `cflk attach <job>` desde el MacBook
- **Then** la segunda línea dice `omarch02 <- mac-mini`

### Scenario: El estado se mueve con el Job
- **Given** un attach abierto a un Job en `running`
- **When** el agente hace una pregunta y aparece el marcador `waiting`
- **Then** en 10 s como mucho la línea dice `waiting`, y vuelve a `running` al contestar

### Scenario: Nada del Job se ejecuta
- **Given** una línea de estado cuyo texto lleva `#(touch <dir>/a)`, `#{session_name}`, `#[fg=red]`, `%`, `'`, `;` y caracteres de control, y una raíz de estado con espacios, comillas y `#`, todo en un directorio temporal propio
- **When** se pone en un servidor tmux real y se expande con `display-message -p '#{E:status-format[1]}'`
- **Then** el texto se ve tal cual sin los controles, la línea sale sin estado porque la ruta no pasa la lista permitida, y en ese directorio no aparece ningún fichero

### Scenario: La línea no rompe el attach
- **Given** un servidor tmux que rechaza `set-option` de la sesión
- **When** hago attach
- **Then** el attach entra igual, con solo la barra de tmux

### Scenario: Solo la sesión del Job
- **Given** dos Jobs en el mismo peer
- **When** hago attach al primero
- **Then** la segunda línea del primero no aparece en la sesión del segundo

### Scenario: Configuración inválida dice qué clave
- **Given** `[quota] claude_api = "no"` y `codex_api = true` con los dos logins
- **When** pido la cuota
- **Then** Claude sale `unknown (configuración inválida: [quota] claude_api)` sin leer su login ni preguntar, y Codex pregunta a su API una vez; con `codex_api = "no"` Claude pregunta y Codex sale de sus rollouts sin leer `auth.json`; con un `config.toml` que no es TOML, Claude sale `configuración inválida: config.toml` y Codex de sus rollouts

### Scenario: .start huérfanos
- **Given** un `jobs/<id>.start` sin `jobs/<id>/job.json` y que nadie tiene cogido
- **When** ejecuto `cflk clean --orphans`
- **Then** se borra con el lock cogido; uno con Job, o cuyo lock tiene otro proceso (un start en curso), se queda

## Fuera de alcance

- `clean --force` de un Job de otro peer sigue diciendo el `ssh … cflk clean` del dueño: reenviarlo pide un op nuevo en el wire, que solo puede salir en una minor.
- Un panel de cuota que se pueda plegar, o una tabla de cuota fuera del tui.
- La primera línea de tmux sigue como está.

## Verificación

- Los goldens del tui a 80×24 y 40×12.
- Los tests de tmux con un servidor real, el del scenario de inyección incluido.
- Un attach real local y otro por ssh a un Job movido, comprobados a mano y apuntados en `docs/runbooks/release.md` (v0.9.1).
- Tests del tui con alturas y anchos mínimos, y con redimensionado: sin panic, alto exacto y ancho ANSI.
