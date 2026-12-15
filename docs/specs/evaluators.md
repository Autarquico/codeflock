---
codename: codeflock
title: cflk eval — comprobar el trabajo de un Job
type: task
status: draft
priority: P1
size: M
issue: null
prs: []
related_issues: []
sub_issues: []
depends_on: [fork-compare]
supersedes: []
related_specs: [fork-compare, promote]
created: 2026-10-10
updated: 2026-12-15
---

# cflk eval — comprobar el trabajo de un Job

## Contexto / problema

Para saber si el trabajo de un Job sirve hay que traerlo (`pull --finish`) o entrar en su terminal y lanzar los tests a mano, con el riesgo de pisar lo que el agente está haciendo. Un eval corre un comando sobre una foto del trabajo, en un worktree aparte del peer dueño, y deja un resultado que `show`, `diff` y `pull --finish --eval` pueden leer.

## Scope

**Entra:**
- **`cflk eval <job> [--wait] [--timeout 10m] -- argv…`:**
  - Op `eval {job, gen, argv, timeout}`. El argv va en el cuerpo y se ejecuta sin shell. Quien quiera un shell lo pide (`-- sh -c '…'`).
  - El dueño hace un snapshot (ver [fork-compare](fork-compare.md)) y crea un worktree limpio en `jobs/<id>/evals/<eid>/wt` con ese commit.
  - Lo corre en una sesión tmux propia, bajo el wrapper (grupo de procesos, `exit`), con el timeout pedido: 10 min por defecto y 2 h como máximo. Al vencer se mata el grupo.
  - El entorno es el del usuario en ese peer, sin las variables de sesión de agentes (`ScrubAgentSession`).
  - Escribe `result.json` con argv, commit, inicio, fin, código de salida y `status`: `passed` (código 0), `failed` (otro código), `timeout` o `error` (no pudo arrancar). Guarda un log acotado a 1 MiB, con el final si se corta.
  - Sin `--wait` vuelve al arrancar y devuelve el id del eval. Con `--wait` espera, imprime el final del log y sale con el código del eval.
  - Al acabar se borra el worktree del eval y quedan `result.json` y el log.
- **Op `eval-show {job, eval}`:** el resultado y el final del log. `cflk eval <job> --show [eid]`; sin id, el último.
- `cflk show <job>` muestra el último eval: estado, commit y hace cuánto.
- **`cflk pull <job> --finish --eval -- argv…`:** antes de traer nada, un eval con `--wait`. Si no pasa, no se trae nada y el Job sigue como estaba.
- Un Job admite un eval a la vez. Otro mientras corre se rechaza y dice cuál corre.
- `cflk clean <job>` borra sus evals.
- Los avisos (`[notify]`) no avisan de los evals en esta versión.
- MCP: `jobs_eval` (perfil write: ejecuta un comando) y `jobs_eval_get` (perfil read).

**No entra:**
- Parsers de junit, go-test-json o TAP: el resultado es el código de salida.
- Evals declarados en el repo (un fichero de configuración) o que corren solos al acabar un turno.
- Reservas de recursos o colas entre peers.

## Criterios de aceptación

### Scenario: Pasa
- **Given** un Job cuyo trabajo pasa `go test ./...`
- **When** ejecuto `cflk eval <job> --wait -- go test ./...`
- **Then** sale 0, `show` dice `passed` con el commit evaluado y el agente no ha visto nada

### Scenario: El agente sigue trabajando
- **Given** un Job `running` que está cambiando ficheros
- **When** corre un eval largo
- **Then** el eval ve el snapshot del momento en que empezó, y el worktree del Job no cambia por el eval

### Scenario: Timeout
- **Given** `--timeout 2s` y un comando que no acaba
- **When** corre
- **Then** el resultado es `timeout`, no queda ningún proceso del eval y se borra su worktree

### Scenario: Sin shell
- **Given** `cflk eval <job> -- echo '$HOME; rm -rf x'`
- **When** corre
- **Then** el log dice literalmente `$HOME; rm -rf x`

### Scenario: pull --finish con eval que falla
- **Given** un Job cuyo trabajo no pasa los tests
- **When** ejecuto `cflk pull <job> --finish --eval -- go test ./...`
- **Then** no se trae la rama, el Job sigue `running` y la salida apunta a `cflk eval <job> --show`

### Scenario: Uno a la vez
- **Given** un eval en marcha
- **When** pido otro
- **Then** se rechaza diciendo cuál corre

## Notas técnicas

- El eval no es un Job: no aparece en `ps` y no se puede mover. Vive en el directorio del Job y se va con `clean`.
- La sesión tmux del eval se llama `cflk-eval-<eid>`, separada de las de los Jobs, y la ve el reconcile de `ps` para no darla por perdida.
- Un eval que corre cuando el Job se mueve sigue en el peer de origen hasta acabar. Su resultado no viaja con el Job.
