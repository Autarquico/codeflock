---
codename: codeflock
title: Avisos cuando un Job espera o termina
type: task
status: shipped
priority: P1
size: M
issue: null
prs: [250]
related_issues: []
sub_issues: []
depends_on: [p2p-peers]
supersedes: []
related_specs: [p2p-peers]
created: 2026-10-10
updated: 2026-12-20
---

# Avisos cuando un Job espera o termina

## Contexto / problema

Delegar un Job sirve de poco si hay que mirar `cflk ps` para saber que espera una respuesta o que ha terminado. Sin daemon no hay nadie vigilando, pero tres procesos viven lo que dura el Job:
- los hooks de Claude, que ponen y quitan el marcador `waiting` (`internal/peer/runner/claude.go`);
- el `notify` de Codex, que es `cflk internal notify` (`internal/peer/runner/notify.go`);
- el wrapper, que escribe `exit` (`internal/peer/runner/wrapper.go`).

Son ellos los que avisan. Decisión (2026-12-15): los canales son **ntfy** y un **`hook = [argv]`** genérico, con el que se enchufa Slack u otra cosa sin código en cflk.

## Scope

**Entra:**
- `[notify]` en `~/.config/cflk/config.toml` de cada peer:
  ```toml
  [notify]
  ntfy = "https://ntfy.sh/mi-topic"    # opcional
  hook = ["/usr/local/bin/aviso"]      # opcional; recibe el aviso en JSON por stdin
  on   = ["waiting", "done", "failed"] # por defecto, los tres
  preview = false                      # opcional: añadir la última línea de la pantalla
  ```
- Avisa el peer que tiene el Job, por el resultado del Job y no por el proceso:
  - **waiting:** cada vez que se pone el marcador `waiting`. Todos los que lo escriben pasan por una sola función, que lo pone y reclama el aviso:
    - el hook `Stop` de Claude, que pasa a ser `cflk internal hook waiting <launchdir>`;
    - `HandleNotify` de Codex;
    - el camino que en el arranque escribe el marcador de un turno que acabó antes de conocer la sesión (`runner.go`, `.turns`).
  - **done / failed:** el wrapper, en cuanto `exit` está escrito (también cuando acaba matando su grupo o no pudo arrancar el agente), lanza el aviso. Este lee `job.json` y `exit`: avisa `done` con código 0 y `failed` con otro código, una señal o un error del wrapper. Un Job parado a propósito, por `stop`, `move` o `pull --finish` (estado `stopping`, `moving` o `finishing`, `StoppingFrom` o `Finish` puestos), no avisa por su salida. (Decisión 2026-12-15: se lee en lugar de reconciliar bajo el candado; el resultado es el mismo y el aviso no toma el candado del Job.)
  - **done por `pull --finish`:** avisa `finishDone`, una sola vez aunque el acuse se repita.
- **Un aviso por turno:**
  - Cada vez que se pone el marcador `waiting`, lleva un id de turno nuevo.
  - El aviso se reclama creando, con `O_EXCL`, `notified/waiting-<turno>` en el directorio del launch. Dos hooks a la vez dan un solo aviso.
  - Cuando el marcador se quita (el usuario responde, `send`) y vuelve a ponerse, es otro turno y otro aviso.
  - Un marcador que Codex da por viejo (`WaitingStale`) no avisa.
  - `done`/`failed` se reclaman igual, con `notified/exit`.
- **Lo que lleva el aviso:**
  - Job, peer, repo, rama, harness y estado; el código de salida si es `failed`.
  - Con `preview = true`, la última línea no vacía de la pantalla, sin secuencias de escape y pasada por `support/redact`. Si un valor de las credenciales del Job (las variables de login de Claude y Codex de su entorno) está en cualquier parte de la pantalla, aunque lo corte un salto de línea, un borde o una elipsis, el aviso sale sin vista previa; también el turno que marca el propio arranque, que no tiene el entorno del Job. Si la captura falla, el aviso sale sin vista previa.
  - A ntfy llega como título y cuerpo. Al hook, como JSON por stdin, con argv fijo y sin shell.
- **Aislado del Job:**
  - El aviso sale de un proceso aparte (sesión nueva, stdio a `/dev/null`).
  - `cflk internal hook` vuelve en menos de 500 ms aunque los dos canales estén colgados.
  - ntfy tiene 10 s, y el hook también; después se mata su grupo de procesos.
  - Los canales fallan por separado.
  - El hook recibe un entorno mínimo (`PATH`, `HOME`, `LANG`), sin las credenciales del Job.
- Un aviso que falla se registra en `events.jsonl` del launch, sin la vista previa, y no afecta al Job.
- `cflk notify test` manda un aviso de prueba por cada canal configurado y dice cuál falló.
- Se borra `config.ClientNotify` (`internal/config/client.go`), que es de la etapa con Controller.

**No entra:**
- Telegram, SMTP o Slack nativos: el hook basta.
- Avisar de `lost`: cuando un peer se reinicia no queda ningún proceso vivo.
- Horas de silencio o preferencias por repo.
- Repartir la configuración desde un peer a los demás.

## Criterios de aceptación

### Scenario: Claude pregunta
- **Given** un peer con `ntfy` configurado y un Job de Claude
- **When** Claude termina un turno y espera, el hook se dispara dos veces a la vez, le respondo y vuelve a esperar
- **Then** llegan dos avisos, uno por turno

### Scenario: Codex acaba antes de conocer su sesión
- **Given** un Job de Codex cuyo primer turno termina antes de que cflk descubra la sesión
- **When** se descubre
- **Then** llega un aviso `waiting`; un hilo interno de Codex que no es la sesión del Job no avisa

### Scenario: Codex pregunta
- **Given** un Job de Codex en un peer con `hook`
- **When** Codex termina un turno
- **Then** el hook recibe un JSON con `state: "waiting"` y el Job

### Scenario: Termina
- **Given** un Job en marcha
- **When** el agente sale con código 0, o con otro
- **Then** llega un aviso `done`, o `failed` con el código de salida

### Scenario: Parar no es terminar
- **Given** un Job en marcha
- **When** lo paro con `stop`, lo muevo, hago `pull --finish` (con el acuse repetido), o sale solo justo mientras lo paro
- **Then** no llega ningún `failed`; `pull --finish` da un solo `done`, y una salida que gana la carrera al `stop` da a lo sumo un aviso

### Scenario: Un canal que falla no afecta al Job
- **Given** un `ntfy` que no responde y un hook que tarda un minuto
- **When** el Job pasa a `waiting`
- **Then** el hook `Stop` vuelve en menos de 500 ms, el Job sigue igual, cada fallo queda en `events.jsonl` y el hook se corta a los 10 s

### Scenario: Sin secretos en el aviso
- **Given** `preview = true` y la pantalla del Job muestra el valor de su token
- **When** se avisa, y cuando el aviso falla
- **Then** ni el aviso ni `events.jsonl` contienen el token

### Scenario: Sin configuración
- **Given** un peer sin `[notify]`
- **When** sus Jobs esperan o terminan
- **Then** no se intenta ningún aviso

### Scenario: Probar
- **Given** `ntfy` y `hook` configurados
- **When** ejecuto `cflk notify test`
- **Then** los dos reciben un aviso de prueba y la salida dice cuál funcionó

## Notas técnicas

- El argv de `cflk internal hook` es un contrato entre versiones, como el de `notify` (ver [binary-distribution-upgrade](binary-distribution-upgrade.md)).
- Si el usuario tiene su propio `notify` de Codex, cflk lo sustituye con `-c notify=…` solo en el Job, como ya hace hoy. Se mantiene así.
