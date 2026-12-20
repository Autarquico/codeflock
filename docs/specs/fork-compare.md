---
codename: codeflock
title: Snapshot, fork y diff de Jobs
type: task
status: shipped
priority: P1
size: L
issue: null
prs: [256, 257, 261]
related_issues: []
sub_issues: []
depends_on: [p2p-peers, peer-versions]
supersedes: []
related_specs: [p2p-peers, evaluators, promote]
created: 2026-10-10
updated: 2026-12-20
---

# Snapshot, fork y diff de Jobs

## Contexto / problema

Probar dos enfoques de la misma tarea (dos agentes, dos harnesses o dos peers) exige hoy copiar el prompt a mano y comparar ramas a ojo. La red de peers ya sabe capturar el worktree de un Job sin tocar su rama: `move` sella con `gitops.Snapshot` (`cmd/cflk/move.go:224`) y luego apunta una ref de la generación siguiente (`:228-234`). v0.7 lo convierte en tres cosas: una foto del trabajo de un Job vivo, un Job nuevo que parte de esa foto y una comparación entre Jobs.

## Scope

**Entra:**
- **Metadatos del Job,** en `job.json` y `JobView`, que viajan con `move`:
  - `base_commit`: el commit del que partió el Job, fijo para siempre. `history` se recorta a 32 entradas y no sirve para esto.
  - `created_at`.
  - `forked_from: {job, commit}`.
  - Un Job de la 0.6 sin `base_commit` usa `history[0]` y lo dice («base aproximada»).
- **Snapshot** (primitiva compartida con [evaluators](evaluators.md) y `diff`):
  - Op `snapshot {job, gen}` en el peer dueño. Bajo el candado del Job comprueba gen y estado: se rechaza en `moving`, `finishing` o `stopping`. Después captura el worktree con `gitops.Snapshot` (las mismas exclusiones y guardas que `move`), sin parar al agente, sin mover la rama `cflk/<id>` y sin tocar los ficheros.
  - La captura de un worktree vivo es la mejor posible, no atómica: un fichero que el agente escribe en ese momento puede salir a medias. Si HEAD cambia durante la captura, se repite una vez y, si vuelve a cambiar, falla con un error que pide repetir.
  - Empuja el commit al mirror de quien pregunta como `refs/cflk/<job>/snap/<n>`, con `<n>` aleatorio, y devuelve `{commit, base, at}`.
  - Las refs `snap/*` las borra quien las usó al acabar (`diff` y `fork`). Las que se quedan huérfanas tras un corte las recoge `cflk clean --snapshots`, que borra las de más de un día en este peer, haya o no un Job local.
- **`cflk fork <job> [--on peer|any] [--harness h] [-- prompt]`:**
  - Snapshot del Job origen y un Job nuevo, de gen 1, que parte de ese commit en el peer elegido (por defecto, el de este comando). El Job origen sigue como estaba.
  - **Con el mismo harness, viaja la conversación** como en `move`: export en el origen e import en el destino.
    - El Job sigue vivo, así que el export toma la sesión hasta la última línea completa; una línea a medio escribir se descarta (`ScanTranscript`).
    - Si la sesión no se puede leer, el fork falla sin crear nada y sugiere `--harness` o un prompt.
  - **Con otro harness, no viaja la conversación:** el Job nuevo arranca de cero en el commit con el prompt dado, o con «Continúa el trabajo de este worktree» si no se da ninguno.
  - **Ops nuevas en el destino:** `fork-prepare {fork_id}` y `fork-activate {fork_id}`.
    - Tienen la misma forma en dos fases que `prepare`/`activate` (`cmd/cflk/move_recv.go`), pero crean un Job nuevo.
    - `fork_id` lo genera quien pide el fork, y el destino escribe su registro antes de crear rama o worktree. Repetir una op con el mismo `fork_id` da el mismo resultado.
    - `cflk fork --abort <fork_id>` deshace un fork a medias. `cflk clean` recoge los registros de fork sin activar de más de una hora.
    - Si se pierde la respuesta de `fork-activate`, `cflk fork --retry <fork_id>` pregunta al destino y no crea un segundo Job.
- **`cflk diff <jobA> [jobB] [--stat|--patch]`:**
  - Con un Job, su trabajo frente a su `base_commit`: snapshot y `git diff base..snapshot`.
  - Con dos, el uno frente al otro: un snapshot de cada uno y `git diff A..B`. Deben ser del mismo repositorio.
  - Por defecto `--stat`. Encima, una tabla por Job: estado, peer, harness, duración desde `created_at` y último eval con su commit (ver [evaluators](evaluators.md)).
  - El diff se hace en el mirror de este peer, nunca en el checkout del usuario.
- MCP: `jobs_fork` (perfil write) y `jobs_diff` (perfil read, con el patch acotado a 64 KiB).

**No entra:**
- Fork desde un punto anterior de la historia («checkpoints»): solo desde ahora.
- Merge automático entre forks.
- Fork de un Job `moving` o `finishing`: se rechaza.

**PRs:** tres.
- 7.1: metadatos, snapshot y `diff`.
- 7.4a: fork a otro harness, con la transferencia, sus reintentos y su abort.
- 7.4b: fork con la conversación.

## Criterios de aceptación

### Scenario: Snapshot sin parar
- **Given** un Job `running` que ha cambiado ficheros sin hacer commit
- **When** pido un snapshot desde otro peer
- **Then** recibo un commit con esos cambios en mi mirror; el Job sigue `running`, su rama no se ha movido y su worktree está igual

### Scenario: Snapshot de un Job que se mueve
- **Given** un Job en `moving`
- **When** pido un snapshot
- **Then** se rechaza sin tocar nada

### Scenario: La base sobrevive a los movimientos
- **Given** un Job movido 33 veces
- **When** ejecuto `cflk diff <job>`
- **Then** el diff es contra el commit del que partió

### Scenario: Fork con el mismo harness
- **Given** un Job de Claude en el Mac mini
- **When** ejecuto `cflk fork <job> --on omarch01`
- **Then** la sesión importada en omarch01 tiene los registros completos de la del origen en ese momento, con otro id de sesión. El fork parte del snapshot y tiene `forked_from`, y el original sigue en el Mac mini. (En la flota, con `realcli`: el fork sabe una palabra que solo estaba en la conversación.)

### Scenario: Fork a otro harness
- **Given** un Job de Claude
- **When** ejecuto `cflk fork <job> --harness codex -- "termina los tests"`
- **Then** arranca un Job de Codex en ese commit, con ese prompt y sin conversación

### Scenario: Un fork que falla no deja restos
- **Given** un destino que falla tras cada paso: tras el registro, tras la rama, tras el worktree y tras importar la sesión
- **When** se hace fork y luego `cflk fork --abort`
- **Then** el destino no tiene Job, rama, worktree ni sesión nuevos, y el origen sigue igual

### Scenario: Respuesta perdida
- **Given** un `fork-activate` que se completó pero cuya respuesta se perdió
- **When** ejecuto `cflk fork --retry <fork_id>`
- **Then** veo el Job creado y no hay un segundo

### Scenario: Diff de dos forks
- **Given** dos forks del mismo Job en peers distintos
- **When** ejecuto `cflk diff A B`
- **Then** veo una tabla con el estado, la duración y el último eval de cada uno, y el `--stat` de A frente a B; no queda ninguna ref `snap/*` en mi mirror

### Scenario: Otra versión
- **Given** un peer de otra minor
- **When** le pido un snapshot o un fork
- **Then** se rechaza como en [peer-versions](peer-versions.md), sin parar nada

## Notas técnicas

- **Protocolo:** los campos y ops nuevos son de la 0.7 y la regla de «misma minor» separa la 0.6. Entre betas de la 0.7, el decodificador estricto rechaza una op o un campo que no conoce con un error que pide igualar la versión. En la prueba de la flota todos los peers llevan la misma beta.
- Las refs `snap/*` son del mirror de quien pregunta. El dueño no guarda nada.
- El export de la conversación reutiliza el de `move` (`exportSession`), con la misma redacción, sin parar el Job.
