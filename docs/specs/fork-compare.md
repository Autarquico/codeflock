---
codename: codeflock
title: Snapshot, fork y diff de Jobs
type: task
status: draft
priority: P1
size: L
issue: null
prs: []
related_issues: []
sub_issues: []
depends_on: [p2p-peers, peer-versions]
supersedes: []
related_specs: [p2p-peers, evaluators, promote]
created: 2026-10-10
updated: 2026-12-15
---

# Snapshot, fork y diff de Jobs

## Contexto / problema

Probar dos enfoques de la misma tarea (dos agentes, dos harnesses o dos peers) exige hoy copiar el prompt a mano y comparar ramas a ojo. La red de peers ya sabe capturar el worktree de un Job sin tocar su rama: `move` sella con `gitops.Snapshot` (`cmd/cflk/move.go:227`) y empuja el commit al mirror del destino. v0.7 lo convierte en tres cosas: una foto del trabajo de un Job vivo, un Job nuevo que parte de esa foto y una comparación entre Jobs.

## Scope

**Entra:**
- **Snapshot** (primitiva compartida con [evaluators](evaluators.md) y `diff`):
  - Op `snapshot {job, gen}` en el peer dueño. Captura el worktree con `gitops.Snapshot` (las mismas exclusiones y guardas que `move`), sin parar al agente, sin mover la rama `cflk/<id>` y sin tocar los ficheros.
  - Empuja el commit al mirror de quien pregunta como `refs/cflk/<job>/snap/<n>`, con `<n>` aleatorio, y devuelve `{commit, base, at}`. `base` es el commit de partida del Job (`history[0]`).
  - Dos snapshots seguidos sin cambios devuelven el mismo commit, porque es el mismo árbol con el mismo padre.
  - `cflk clean <job>` borra las refs `snap/*` de ese Job en este peer.
- **`cflk fork <job> [--on peer|any] [--harness h] [-- prompt]`:**
  - Snapshot del Job origen y un Job nuevo, de gen 1, que parte de ese commit en el peer elegido (por defecto, el de este comando). El Job origen sigue como estaba.
  - Con el mismo harness viaja la conversación, como en `move`: export en el origen e import en el destino. El fork sigue la conversación desde donde estaba.
  - Con otro harness no viaja la conversación: arranca de cero en el commit con el prompt dado, o con «Continúa el trabajo de este worktree» si no se da ninguno.
  - El Job nuevo guarda `forked_from: {job, commit}`, que `show` muestra.
  - Ops nuevas en el destino: `fork-prepare` y `fork-activate`, con la misma forma en dos fases que `prepare`/`activate` (`cmd/cflk/move_recv.go`), pero crean un Job nuevo. Un fork que falla a medias no deja nada en el destino.
- **`cflk diff <jobA> [jobB] [--stat|--patch]`:**
  - Con un Job, su trabajo frente a su base: snapshot y `git diff base..snapshot`.
  - Con dos, el uno frente al otro: un snapshot de cada uno y `git diff A..B`. Deben ser del mismo repositorio.
  - Por defecto `--stat`. Encima, una tabla por Job: estado, peer, harness, duración desde `created_at` y último eval (si hay, ver [evaluators](evaluators.md)).
  - El diff se hace en el mirror de este peer, nunca en el checkout del usuario.
- MCP: `jobs_fork` (perfil write) y `jobs_diff` (perfil read, con el patch acotado a 64 KiB).

**No entra:**
- Fork desde un punto anterior de la historia («checkpoints»): solo desde ahora.
- Merge automático entre forks.
- Fork de un Job `moving` o `finishing`: se rechaza.

## Criterios de aceptación

### Scenario: Snapshot sin parar
- **Given** un Job `running` que ha cambiado ficheros sin hacer commit
- **When** pido un snapshot desde otro peer
- **Then** recibo un commit con esos cambios en mi mirror; el Job sigue `running`, su rama no se ha movido y su worktree está igual

### Scenario: Fork con el mismo harness
- **Given** un Job de Claude en el Mac mini que sabe una palabra que solo está en su conversación
- **When** ejecuto `cflk fork <job> --on omarch01` y pregunto al fork por la palabra
- **Then** el fork la sabe, parte del snapshot, tiene `forked_from` y el original sigue en el Mac mini

### Scenario: Fork a otro harness
- **Given** un Job de Claude
- **When** ejecuto `cflk fork <job> --harness codex -- "termina los tests"`
- **Then** arranca un Job de Codex en ese commit, con ese prompt y sin conversación

### Scenario: Un fork que falla no deja restos
- **Given** un destino que falla tras recibir el código y antes de activar
- **When** se hace fork
- **Then** el destino no tiene Job ni worktree nuevos, y el origen sigue igual

### Scenario: Diff de dos forks
- **Given** dos forks del mismo Job en peers distintos
- **When** ejecuto `cflk diff A B`
- **Then** veo una tabla con el estado, la duración y el último eval de cada uno, y el `--stat` de A frente a B

### Scenario: Diff contra la base
- **Given** un Job
- **When** ejecuto `cflk diff <job> --patch`
- **Then** veo su trabajo frente al commit del que partió

### Scenario: Otra versión
- **Given** un peer de otra minor
- **When** le pido un snapshot o un fork
- **Then** se rechaza como en [peer-versions](peer-versions.md), sin parar nada

## Notas técnicas

- `forked_from` va en `job.json` y en `JobView`, que es un cambio de protocolo dentro de la 0.7. La regla de «misma minor» lo cubre.
- Las refs `snap/*` son del mirror de quien pregunta. El dueño no guarda nada.
- El export de la conversación reutiliza el de `move` (`exportSession`), con la misma redacción.
