---
codename: codeflock
title: cflk eval — comprobar el trabajo de un Job
type: task
status: shipped
priority: P1
size: M
issue: null
prs: [258, 260]
related_issues: []
sub_issues: []
depends_on: [fork-compare]
supersedes: []
related_specs: [fork-compare, promote]
created: 2026-10-10
updated: 2026-12-20
---

# cflk eval — comprobar el trabajo de un Job

## Contexto / problema

Para saber si el trabajo de un Job sirve hay que traerlo (`pull --finish`) o entrar en su terminal y lanzar los tests a mano, con el riesgo de pisar lo que el agente está haciendo. Un eval corre un comando sobre una foto del trabajo, en un worktree aparte del peer dueño, y deja un resultado que `show`, `diff` y `pull --finish --eval` pueden leer.

## Confianza

Un eval ejecuta un comando arbitrario en el peer dueño, con todos los privilegios del usuario en ese peer y con su entorno, credenciales incluidas. No es una frontera nueva: un peer de la red ya puede abrir `ssh peer` y hacer lo mismo ([p2p-peers](p2p-peers.md)). El worktree aparte separa el trabajo del agente del eval, pero no es aislamiento de seguridad.

- Por MCP, `jobs_eval` solo existe en el perfil write y por stdio. Por HTTP ([mcp-http](mcp-http.md)) no se ofrece, porque ahí el control de acceso es un token y no ssh.
- El log del eval puede contener lo que el comando imprima, secretos incluidos. Se guarda 0600 en el peer dueño y solo se sirve por `eval-show`, igual que la pantalla de un Job.

## Scope

**Entra:**
- **`cflk eval <job> [--wait] [--timeout 10m] -- argv…`:**
  - Op `eval {job, gen, argv, timeout}`. El argv va en el cuerpo y se ejecuta sin shell. Quien quiera un shell lo pide (`-- sh -c '…'`).
  - El dueño hace un snapshot (ver [fork-compare](fork-compare.md)) y crea un worktree limpio en `jobs/<id>/evals/<eid>/wt` con ese commit.
  - Lo corre en una sesión tmux propia, bajo el wrapper, con el timeout pedido: 10 min por defecto y 2 h como máximo; otro valor se rechaza.
  - Al vencer, el wrapper mata el grupo de procesos como hace `stop` (`internal/peer/runner/stop.go`). Un proceso que se escapó del grupo no lo ve. Si quedan supervivientes del grupo, el resultado lo dice (`survivors: true`).
  - El entorno es el del usuario en ese peer, sin las variables de sesión de agentes (`ScrubAgentSession`).
  - Escribe `result.json` con argv, commit, inicio, fin, código de salida y `status`: `passed` (código 0), `failed` (otro código o una señal), `timeout` o `error` (no pudo arrancar).
  - Guarda un log acotado a 1 MiB, con el principio y el final si se corta.
  - Sin `--wait`, vuelve al arrancar con el id del eval. Con `--wait`, espera e imprime el final del log. Sale con 0 (`passed`), 1 (`failed`), 124 (`timeout`) o 125 (`error`). Si se corta la conexión, el eval sigue y `--show` lo encuentra.
  - Al acabar se borra el worktree del eval y quedan `result.json` y el log. Se guardan los 10 últimos evals de cada Job.
  - Un eval cuyo wrapper muere sin escribir `exit` lo da por `error` el siguiente `eval-show` o `ps`, igual que un Job `lost`.
- **Op `eval-show {job, eval}`:**
  - Devuelve el resultado, o `running` con el log hasta ahora, y el final del log.
  - `cflk eval <job> --show [eid]` muestra uno; sin id, el último. Sin evals, lo dice.
- `cflk show <job>` muestra el último eval: estado, commit evaluado y hace cuánto.
- **`cflk pull <job> --finish --eval -- argv…`:**
  - El eval corre sobre el commit que sella el propio finish, no sobre un snapshot anterior, así que lo evaluado es exactamente lo que se trae.
  - Entre sellar y traer, el finish espera el eval con `--wait`.
  - Si no pasa, el finish se abandona como con `pull --finish --abort`: no se trae nada y el Job vuelve a como estaba.
- **Un eval a la vez por Job,** con un candado en el directorio del Job:
  - otro eval se rechaza y dice cuál corre;
  - `move`, `clean` y `pull --finish` sin `--eval` se rechazan mientras hay uno en marcha.
- `cflk clean <job>` borra sus evals.
- Los avisos (`[notify]`) no avisan de los evals en esta versión.
- MCP: `jobs_eval` (perfil write, solo stdio) y `jobs_eval_get` (perfil read).

**No entra:**
- Parsers de junit, go-test-json o TAP: el resultado es el código de salida.
- Evals declarados en el repo (un fichero de configuración) o que corren solos al acabar un turno.
- Reservas de recursos o colas entre peers.

**PRs:** dos. Primero ejecución, supervisión y `eval-show`; después `pull --finish --eval` y MCP (7.3a, 7.3b).

## Criterios de aceptación

### Scenario: Pasa
- **Given** un Job cuyo trabajo pasa `go test ./...`
- **When** ejecuto `cflk eval <job> --wait -- go test ./...`
- **Then** sale 0 y `show` dice `passed` con el commit evaluado. El estado del Job, su rama, su índice, su worktree y su pantalla no cambian.

### Scenario: El agente sigue trabajando
- **Given** un Job `running` que está cambiando ficheros
- **When** corre un eval largo
- **Then** el eval ve el snapshot del momento en que empezó, y el worktree del Job no cambia por el eval

### Scenario: Timeout
- **Given** `--timeout 2s` y un comando que no acaba
- **When** corre
- **Then** el resultado es `timeout`, `--wait` sale con 124, no queda ningún proceso del grupo del eval y se borra su worktree

### Scenario: Sin shell
- **Given** `cflk eval <job> -- echo '$HOME; rm -rf x'`
- **When** corre
- **Then** el log dice literalmente `$HOME; rm -rf x`

### Scenario: pull --finish con eval que falla
- **Given** un Job cuyo trabajo no pasa los tests
- **When** ejecuto `cflk pull <job> --finish --eval -- go test ./...`
- **Then** no se trae la rama, el Job vuelve a su estado anterior y la salida apunta a `cflk eval <job> --show`

### Scenario: Lo que se trae es lo evaluado
- **Given** un agente que cambia ficheros mientras corre `pull --finish --eval`
- **When** el eval pasa
- **Then** el commit traído es el mismo que evaluó el eval

### Scenario: Uno a la vez
- **Given** un eval en marcha
- **When** pido otro, un `move` o un `clean`
- **Then** se rechazan diciendo cuál corre

### Scenario: Log largo
- **Given** un comando que imprime 5 MiB
- **When** acaba
- **Then** el log ocupa 1 MiB, con su principio y su final

## Notas técnicas

- El eval no es un Job: no aparece en `ps` y no se puede mover. Vive en el directorio del Job y se va con `clean`.
- La sesión tmux del eval se llama `cflk-eval-<eid>`, separada de las de los Jobs, y la ve el reconcile de `ps` para no darla por perdida.
- Si el disco se llena al crear el worktree o al escribir el log, el resultado es `error` y el worktree se borra. Un worktree que no se pudo borrar lo recoge el siguiente eval o `clean`.
