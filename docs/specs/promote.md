---
codename: codeflock
title: pull --finish --pr y --merge
type: task
status: shipped
priority: P2
size: S
issue: null
prs: [255]
related_issues: []
sub_issues: []
depends_on: [p2p-peers]
supersedes: []
related_specs: [evaluators, fork-compare]
created: 2026-10-10
updated: 2026-12-20
---

# pull --finish --pr y --merge

## Contexto / problema

`cflk pull <job> --finish --push` deja la rama `cflk/<id>` en origin (`cmd/cflk/finish.go`). Lo siguiente es siempre lo mismo: abrir un PR y, a veces, mergearlo. Se hace con `gh` en el checkout del usuario, el peer desde el que se ejecuta el comando, que es donde ya están sus credenciales de GitHub. Las credenciales de `gh` no salen de ese peer: no viajan en el protocolo ni se pasan a ningún Job.

## Scope

**Entra:**
- **`cflk pull <job> --finish --pr [--title t] [--draft]`:**
  - Implica `--push`. Tras empujar la rama:
    - busca un PR abierto de `cflk/<id>` (`gh pr list --head`);
    - si no hay, ejecuta `gh pr create --head cflk/<id> --base <rama por defecto> --title <t> --body-file <f>`.
  - `gh` corre en el directorio del comando y se ata a su `origin`, el mismo repositorio que `finish` comprueba frente al del Job (`--repo` con el de `origin`).
  - Título: `--title`, o `cflk/<id>` si no se da. El prompt del Job no se publica: no se guarda y podría llevar lo que el usuario no quiere en un PR.
  - Cuerpo: el Job, su peer, su harness, su duración si el Job la tiene ([fork-compare](fork-compare.md) añade `created_at`) y el último eval, siempre con el commit que evaluó ([evaluators](evaluators.md)).
  - Reintentar es seguro. Un push hecho sin acuse lo repite `finishedAlready`. Un PR creado sin respuesta lo encuentra la búsqueda.
  - Sin `gh`, o sin sesión de `gh`, la rama queda empujada, el Job queda `done` y la salida dice cómo abrir el PR a mano. El comando sale con error.
- **`cflk pull <job> --finish --merge [--strategy squash|merge|rebase] [--now]`:**
  - Implica `--pr`. Solo desde un terminal: sin terminal se niega antes de hacer nada.
  - Antes del push enseña el repositorio, la base y el commit sellado, y pide que se escriba `merge`.
  - Tras crear o encontrar el PR comprueba que su cabeza es ese commit sellado. Después ejecuta `gh pr merge <número> --auto --<strategy> --match-head-commit <sha>`.
  - Si el repo no admite auto-merge, falla y lo dice. `--now` mergea sin `--auto`, pero sigue exigiendo `--match-head-commit`.
  - Si el merge falla, el PR queda abierto y la salida lo dice. Repetir el comando no crea otro PR.
  - Nunca toca el checkout del usuario: no cambia de rama ni hace pull.
- `--eval -- argv` (de [evaluators](evaluators.md)) va antes que todo esto: si no pasa, no hay push, ni PR, ni merge.
- **MCP:** `jobs_pull` gana `pr` (perfil write). No hay `merge` por MCP: un modelo no puede dar el consentimiento del usuario, así que el merge se queda en el terminal.

**No entra:**
- GitLab u otros hosts: solo `gh`.
- Borrar la rama tras el merge, que lo hace la configuración del repo.
- Esperar a que el merge se complete.

**PRs:** uno (7.2).

## Criterios de aceptación

### Scenario: PR
- **Given** un Job terminado y `gh` con sesión
- **When** ejecuto `cflk pull <job> --finish --pr --title "arregla x"`
- **Then** la rama está en origin, hay un PR con ese título y la salida da su URL

### Scenario: PR que ya existe
- **Given** un PR abierto de `cflk/<id>`
- **When** repito `--finish --pr`
- **Then** no se crea otro y la salida da la URL del existente

### Scenario: Sin gh
- **Given** una máquina sin `gh`
- **When** ejecuto `--finish --pr`
- **Then** la rama queda empujada, el Job `done`, y la salida dice el comando de `gh` que falta

### Scenario: Merge con confirmación
- **Given** un Job terminado
- **When** ejecuto `--finish --merge` y no escribo `merge`
- **Then** no se empuja nada, no se crea PR y el Job sigue como estaba

### Scenario: La cabeza cambió
- **Given** un PR de `cflk/<id>` cuya rama tiene un commit que no es el sellado
- **When** ejecuto `--finish --merge`
- **Then** no se mergea y la salida dice qué commit esperaba y cuál encontró

### Scenario: Sin terminal
- **Given** `--finish --merge` con la entrada redirigida
- **When** se ejecuta
- **Then** se niega antes de hacer nada

### Scenario: Eval que falla
- **Given** `--finish --merge --eval -- go test ./...` y unos tests que fallan
- **When** se ejecuta
- **Then** no hay push, ni PR, ni merge

## Notas técnicas

- `gh` se ejecuta con argv fijo. El título va como argumento propio y el cuerpo por `--body-file`, en un fichero temporal 0600 que se borra al acabar. Nada pasa por un shell.
- Los tests usan un `gh` falso en el PATH, como los de `mcp install`, con títulos vacíos, multilínea, Unicode y que empiezan por `-`.
