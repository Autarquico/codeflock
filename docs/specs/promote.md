---
codename: codeflock
title: pull --finish --pr y --merge
type: task
status: draft
priority: P2
size: S
issue: null
prs: []
related_issues: []
sub_issues: []
depends_on: [p2p-peers]
supersedes: []
related_specs: [evaluators, fork-compare]
created: 2026-10-10
updated: 2026-12-15
---

# pull --finish --pr y --merge

## Contexto / problema

`cflk pull <job> --finish --push` deja la rama `cflk/<id>` en origin (`cmd/cflk/finish.go`). Lo siguiente es siempre lo mismo: abrir un PR y, a veces, mergearlo. Se hace con `gh` en el checkout del usuario, que es donde ya están sus credenciales de GitHub. Los peers nunca las ven.

## Scope

**Entra:**
- **`cflk pull <job> --finish --pr [--title t] [--draft]`:**
  - Implica `--push`. Tras empujar la rama ejecuta `gh pr create --head cflk/<id> --base <rama por defecto> --title … --body-file …` en el directorio del comando.
  - Título por defecto: la primera línea del prompt del Job, acotada a 72 caracteres. Cuerpo: el Job, su peer, su harness, su duración y el último eval si hay ([evaluators](evaluators.md)).
  - Si ya hay un PR abierto de esa rama, lo dice con su URL y no crea otro.
  - Sin `gh`, o sin sesión de `gh`, la rama queda empujada, el Job queda `done` y la salida dice cómo abrir el PR a mano. El comando sale con error.
- **`cflk pull <job> --finish --merge`:**
  - Implica `--pr`. Tras crear (o encontrar) el PR ejecuta `gh pr merge --auto --squash`, o `--merge`/`--rebase` con `--strategy`. Si el repo no admite auto-merge, mergea directamente.
  - Antes de nada pide confirmación en el terminal: «mergear cflk/<id> en <base>». `--yes` la salta. Sin terminal y sin `--yes` se niega.
  - Nunca toca el checkout del usuario: no cambia de rama ni hace pull.
- `--eval -- argv` (de [evaluators](evaluators.md)) va antes que todo esto: si no pasa, no hay push, ni PR, ni merge.
- **MCP:** `jobs_pull` gana `pr` (perfil write) y `merge` (perfil write). `merge` exige `confirm: "merge cflk/<id>"` literal en los argumentos. Si falta, devuelve el texto que hay que poner, sin mergear.

**No entra:**
- GitLab u otros hosts: solo `gh`.
- Borrar la rama tras el merge, que lo hace la configuración del repo.
- Esperar a que el merge se complete.

## Criterios de aceptación

### Scenario: PR
- **Given** un Job terminado y `gh` con sesión
- **When** ejecuto `cflk pull <job> --finish --pr`
- **Then** la rama está en origin, hay un PR con el título del prompt y la salida da su URL

### Scenario: PR que ya existe
- **Given** un PR abierto de `cflk/<id>`
- **When** repito `--finish --pr`
- **Then** no se crea otro y la salida da la URL del existente

### Scenario: Sin gh
- **Given** una máquina sin `gh`
- **When** ejecuto `--finish --pr`
- **Then** la rama queda empujada, el Job `done`, y la salida dice el comando de `gh` que falta

### Scenario: Merge con confirmación
- **Given** un PR creado por `--pr`
- **When** ejecuto `--finish --merge` y respondo que no
- **Then** no se mergea nada y el PR sigue abierto

### Scenario: Merge desde MCP sin confirmar
- **Given** un modelo con perfil write
- **When** llama a `jobs_pull` con `merge: true` sin `confirm`
- **Then** no se mergea y el resultado dice qué `confirm` hace falta

### Scenario: Eval que falla
- **Given** `--finish --merge --eval -- go test ./...` y unos tests que fallan
- **When** se ejecuta
- **Then** no hay push, ni PR, ni merge

## Notas técnicas

- `gh` se ejecuta con argv fijo y el título y el cuerpo por `--body-file` desde un fichero temporal. Nada pasa por un shell.
- Los tests usan un `gh` falso en el PATH, como los de `mcp install`.
