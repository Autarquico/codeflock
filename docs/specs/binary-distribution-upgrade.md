---
codename: codeflock
title: Actualizar cflk en los peers
type: task
status: shipped
priority: P1
size: M
issue: null
prs: [249]
related_issues: []
sub_issues: []
depends_on: [peer-versions]
supersedes: []
related_specs: [p2p-peers, peer-versions, release-installer-site]
created: 2026-10-10
updated: 2026-12-20
---

# Actualizar cflk en los peers

## Contexto / problema

Cada peer tiene su `cflk`, instalado con `install.sh` (firmado) o con Homebrew. Hoy, para actualizar la flota, hay que entrar en cada máquina. Con la regla de [misma minor](peer-versions.md), un peer atrasado deja de hablar con los demás, así que actualizar tiene que poder ordenarse desde cualquier peer. La versión anterior de esta spec suponía un Controller que servía los binarios (`/v1/binaries`); eso se descarta.

## Scope

**Entra:**
- `cflk peers upgrade [peer…|--all] [--version vX.Y.Z] [--dry-run]`.
  - Sin `--version` instala **la versión de este cflk**, así que la flota converge a la de quien lo pide.
  - Una versión que no es semver (`dev`) exige `--version`.
  - `--all` incluye este peer.
- Op `upgrade {release}`, que todo peer acepta aunque sea de otra minor (ver [peer-versions](peer-versions.md)). Su forma no cambia entre versiones.
- En el peer, `cflk` hace en Go lo mismo que `install.sh`:
  1. Descarga `checksums.txt` y `checksums.txt.sig` de la release.
  2. Comprueba que `ssh-keygen` existe y sabe verificar firmas: se verifica una firma de prueba embebida, como hace `verify_the_verifier` en `install.sh`. Si no puede, se niega y lo dice.
  3. Verifica la firma con `ssh-keygen -Y verify` contra la raíz de confianza **embebida en el binario**: principal `release@codefabric`, namespace `codefabric-release` y `revoked_keys`, como `packaging/release/verify-asset.sh`. Es la misma raíz que la de `install.sh`, y un test comprueba que coinciden. Los tests usan otra raíz, que solo puede inyectarse desde código de test.
  4. Comprueba la cabecera `version:`, descarga el tarball de su plataforma y comprueba su sha256.
  5. Deja el binario nuevo junto al actual (`os.Executable()` resuelto), comprueba que `cflk version --json` del candidato da exactamente esa versión (sin la `v` inicial) y hace un `rename` atómico.
- Dos `upgrade` a la vez en un peer se serializan con un candado en el directorio de estado: el segundo espera o responde que hay uno en curso.
- Si quien pidió el upgrade pierde la respuesta, un `hello` posterior dice qué versión quedó; la salida lo hace así y no da el peer por fallido sin preguntar.
- Una instalación de Homebrew (ruta bajo un `Cellar`) no se toca: el peer responde con la pista `brew upgrade codeflock`.
- Los Jobs en marcha siguen, porque su wrapper es un proceso del binario viejo. Los argv de `cflk internal wrapper` y `cflk internal notify` son un contrato estable entre versiones: Codex guarda el de `notify` en su configuración de cada launch.
- `--dry-run` muestra la versión actual de cada peer y la que se instalaría.
- La salida dice, por peer, de qué versión a qué versión pasó o por qué no.

**No entra:**
- Los peers 0.5, que no tienen la op: se actualizan a mano una vez (`curl …/install.sh | CFLK_VERSION=v0.6.0 sh`), como explica la guía.
- Enviar el binario por ssh desde quien lo pide: cada peer lo descarga, porque solo él conoce su plataforma.
- Volver atrás automáticamente. `--version` admite una versión anterior.
- Ejecutar `doctor --fix` o `mcp install` después de actualizar; la salida lo sugiere.

## Criterios de aceptación

### Scenario: Actualizar la flota a mi versión
- **Given** este peer en 0.6.1 y dos peers en 0.6.0
- **When** ejecuto `cflk peers upgrade --all`
- **Then** los dos pasan a 0.6.1, `cflk peers` lo muestra y este peer sale como «ya en 0.6.1»

### Scenario: Un peer de otra minor
- **Given** un peer en 0.6.0 y este en 0.7.0
- **When** ejecuto `cflk peers upgrade <peer>`
- **Then** pasa a 0.7.0 y deja de salir `outdated`

### Scenario: Firma que no verifica
- **Given** una release cuyo `checksums.txt` no está firmado con la raíz embebida
- **When** un peer intenta instalarla
- **Then** no cambia nada en ese peer y el error lo dice

### Scenario: Binario que no coincide
- **Given** un tarball cuyo sha256 no es el de `checksums.txt`, o un binario que no imprime la versión pedida
- **When** un peer intenta instalarlo
- **Then** el binario anterior sigue en su sitio, intacto

### Scenario: Homebrew
- **Given** un peer con el `cflk` de Homebrew
- **When** intento actualizarlo
- **Then** no se toca y la respuesta dice `brew upgrade codeflock`

### Scenario: Jobs en marcha
- **Given** un Job `running` en un peer
- **When** actualizo ese peer
- **Then** el Job sigue `running`, y `stop`, `resume` y `move` funcionan con el binario nuevo

### Scenario: Sin ssh-keygen que verifique
- **Given** un peer sin `ssh-keygen`, o con uno anterior a OpenSSH 8.2
- **When** lo intento actualizar
- **Then** no cambia nada y la respuesta dice qué falta

### Scenario: Clave revocada
- **Given** una release firmada con una clave que está en `revoked_keys`
- **When** un peer la intenta instalar
- **Then** se niega y el binario anterior sigue

### Scenario: Reemplazo con un Job vivo, en Linux y en macOS
- **Given** un Job con su wrapper en marcha en un peer Linux y otro macOS
- **When** el binario se reemplaza
- **Then** una invocación nueva de `cflk` usa el binario nuevo, el siguiente hook del Job (`internal hook`/`notify`) funciona, y `stop`, `resume` y `move` del Job funcionan (CI en los dos sistemas)

### Scenario: Raíz de confianza
- **Given** el repo
- **When** comparo la raíz embebida con el bloque de `install.sh`
- **Then** son la misma (test)

## Notas técnicas

- La verificación reutiliza el formato de `packaging/release/verify-asset.sh`: `allowed_signers` y `revoked_keys` sacados de los bloques `# BEGIN …` de `install.sh` con `go:embed`.
- `CFLK_RELEASE_BASE_URL` en el entorno del peer cambia de dónde se descarga (tests y mirrors), igual que en `install.sh`.
- Los tests usan un servidor HTTP local y una release firmada con `packaging/release/testkey.sh`.
- El `rename` se hace en el directorio del binario, que tiene que poder escribirse. Si no se puede, falla antes de descargar nada.
- `cflk version --json` ya existe (`internal/cli/version.go`, flag global `--json`); su salida es parte del contrato.
