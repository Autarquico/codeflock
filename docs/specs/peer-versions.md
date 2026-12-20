---
codename: codeflock
title: Versiones en la red de peers
type: task
status: shipped
priority: P1
size: M
issue: null
prs: [248, 253]
related_issues: []
sub_issues: []
depends_on: [p2p-peers]
supersedes: []
related_specs: [p2p-peers, binary-distribution-upgrade]
created: 2026-12-15
updated: 2026-12-20
---

# Versiones en la red de peers

## Contexto / problema

El protocolo `cflk peer` rechaza cualquier op o campo que no conoce (`internal/peer/wire/wire.go`: `shapes`, y `DisallowUnknownFields` al leer la cabecera). Un peer 0.5 responde `CF_INVALID_REQUEST` con `unknown field`. Desde la v0.6 cada versión añade ops y campos (`upgrade`, `eval`, `usage`…), y entre peers de distinta versión saldrían errores de decodificación que no explican qué pasa. `Hello` ya trae `Version` (`peerService.Hello`), pero `fleet.Peers` (`cmd/cflk/fleet.go`) la descarta.

Decisión (2026-12-15): **los peers hablan entre sí solo dentro de la misma minor.** No hay ops condicionadas por versión; `cflk peers upgrade` ([binary-distribution-upgrade](binary-distribution-upgrade.md)) pone la flota al día.

## Scope

**Entra:**

- **Compatibilidad:** dos versiones son compatibles si comparten major y minor (`0.6.0` y `0.6.2-beta.1`). Una versión que no es semver (`dev`, compilaciones locales) es compatible con todas, y `cflk peers` la marca. La regla vive en una sola función, con test de tabla.
- **`hello` congelado:** `hello` va sin versión, y su petición y su respuesta no cambian nunca. Así se puede saber la versión de un peer de cualquier versión antes de pedirle nada más.
- **Versión en cada petición:** toda petición que no es `hello` lleva `version`, la de quien pregunta. La pone un único sitio, `remote.Call`, para cualquier op: `ps`, el `mirror` que va antes de un push, `prepare`, `finish`… El attach remoto, que no lleva cabecera, la recibe en su argv: `cflk peer attach --caller-version X JOB`.
- **El servidor comprueba antes que nada:** justo después de leer la cabecera, antes de validar la op y antes de leer el cuerpo.
  - A una petición sin versión, o de otra minor (salvo `hello` y `upgrade`), responde `CF_VERSION_INCOMPATIBLE` con las dos versiones. Lo mismo a una op que no conoce de un llamante de otra minor, en vez de `CF_INVALID_REQUEST`.
  - Una cabecera mal formada sigue dando `CF_INVALID_REQUEST`.
  - El attach remoto se niega igual, antes de abrir tmux.
- **Quien pregunta, ante un peer incompatible:**
  - Si el peer responde `CF_VERSION_INCOMPATIBLE`, o `CF_INVALID_REQUEST` con `unknown field "version"` (un 0.5), `remote.Call` lo devuelve como `CF_VERSION_INCOMPATIBLE`.
  - `fleet` hace entonces un `hello` sin versión, dentro del mismo plazo, para saber qué versión tiene. Si ese `hello` falla, se queda con el error original.
  - `ps` y `peers_list` muestran ese peer como `outdated`, con su versión y sin sus Jobs. `cflk peers` muestra la versión de todos.
  - Un comando dirigido a un Job o a un peer de otra minor (`show`, `move --to`, `run --on`…) falla con `CF_VERSION_INCOMPATIBLE` y la pista para actualizar.
  - `run --on any` elige solo entre peers compatibles.
  - No se empuja nada con git a un peer incompatible: el `mirror` previo ya se rechaza.
- **La pista para actualizar depende del peer:** a un 0.5, que no tiene `upgrade`, se le da el comando de `install.sh` con `CFLK_VERSION`; a uno ≥ 0.6, `cflk peers upgrade <peer>`.
- **Fechas en el Job:** `created_at` del Job y `at` en cada entrada de `history`, en RFC 3339 y UTC.
  - Están en `job.json`, en `JobView` y en la `history` de un movimiento.
  - Se conservan en movimientos, reintentos y cadenas A→B→C.
  - En un Job de la 0.5 faltan, y nada falla por ello.
- `cflk doctor` avisa si hay peers de otra minor.

**No entra:**
- Compatibilidad entre minors o negociación de capacidades.
- `forked_from`: llega con `fork` en la v0.7, que con esta regla puede cambiar el protocolo sin coste.
- Migrar los `job.json` de la 0.5.

## Criterios de aceptación

### Scenario: Ver versiones
- **Given** tres peers, dos con 0.6.0 y uno con 0.6.1
- **When** ejecuto `cflk peers`
- **Then** veo la versión de cada uno y ninguno sale `outdated`

### Scenario: Un peer 0.5
- **Given** este peer en 0.6.0 y otro con el binario real de la 0.5.0
- **When** ejecuto `cflk ps` y `cflk peers`
- **Then** el 0.5.0 sale `outdated`, con su versión, sin Jobs y con la pista de `install.sh`; a ese peer le llegan un `ps` rechazado y un `hello`, nada más

### Scenario: El servidor rechaza a otra minor
- **Given** un peer en 0.6.0
- **When** recibe un `ps` sin `version`, un `ps` con `0.5.0`, una op `eval` (que no conoce) con `0.7.0` y una cabecera que no es JSON
- **Then** responde `CF_VERSION_INCOMPATIBLE` a las tres primeras y `CF_INVALID_REQUEST` a la última, sin leer cuerpos ni tocar Jobs; `hello` sin versión sigue respondiendo

### Scenario: Attach a otra minor
- **Given** un Job en un peer de otra minor
- **When** ejecuto `cflk attach <job>`
- **Then** falla con `CF_VERSION_INCOMPATIBLE` antes de abrir ninguna sesión de tmux, en los dos sentidos

### Scenario: Colocar y mover
- **Given** dos peers, uno compatible y otro de otra minor con menos Jobs
- **When** ejecuto `cflk run --on any` y `cflk move <job> --to <el incompatible>`
- **Then** el run va al compatible; el move falla antes de parar el agente y sin empujar nada

### Scenario: Compilación local
- **Given** este peer con versión `dev`
- **When** hablo con peers 0.6.0
- **Then** funciona, y `cflk peers` marca la versión `dev`

### Scenario: Fechas en el Job
- **Given** un Job lanzado en A, movido a B y luego a C
- **When** ejecuto `cflk show --json` en C
- **Then** trae el `created_at` de A y el `at` en UTC de cada entrada de `history`; un Job de la 0.5 los trae vacíos y nada falla

## Notas técnicas

- `wire.Request.Version` lleva `omitempty`. La comprobación va entre el decodificado de la cabecera y `Validate`.
- `ps` sigue por debajo de 5 s: el `hello` extra solo se hace a los peers que rechazaron la versión.
- El test contra la 0.5 real es opt-in (`realcli`): descarga `v0.5.0-beta.3` con `install.sh` en un directorio temporal.
