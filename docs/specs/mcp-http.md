---
codename: codeflock
title: Servidor MCP por HTTP
type: task
status: shipped
priority: P2
size: M
issue: 143
prs: [254]
related_issues: [143]
sub_issues: []
depends_on: [p2p-peers]
supersedes: []
related_specs: [mcp-server, p2p-peers]
created: 2026-12-15
updated: 2026-12-20
---

# Servidor MCP por HTTP

## Contexto / problema

`cflk mcp serve` solo habla por stdio (`internal/mcp/server.go`, `Serve`): el cliente MCP tiene que lanzar `cflk` en su propia máquina. #143 pide transporte HTTP, para que lo use un cliente que no puede lanzar procesos o que corre en otra máquina de la tailnet. Decisión (2026-12-15): entra en v0.6.

Por ssh, el control de acceso lo da ssh. Por HTTP no hay nada equivalente, así que hacen falta un token y cuidado con dónde aparece.

## Scope

**Entra:**

- **`cflk mcp serve --http <addr> [--profile read|write]`:** transporte Streamable HTTP del go-sdk (`StreamableHTTPHandler`), con los tools de stdio para ese perfil salvo `jobs_attach`, que por HTTP no existe porque ocuparía el terminal o abriría una ventana en la máquina del servidor. El perfil por defecto por HTTP es `read`; el de stdio sigue siendo `write`.
- **Token:**
  - Se exige `Authorization: Bearer <token>` en toda petición, con cualquier método, y se compara en tiempo constante.
  - Vive en `~/.config/cflk/mcp-token`:
    - `serve` lo crea si no existe, con 32 bytes aleatorios, de forma atómica y con permisos 0600;
    - rechaza un fichero que no sea del usuario o tenga más permisos que 0600.
  - `cflk mcp token` dice dónde está, sin imprimirlo. `cflk mcp token --rotate` lo cambia de forma atómica.
  - El servidor lee el token en cada petición, así que tras una rotación la siguiente petición con el viejo se rechaza. Un stream ya abierto no se corta. (Decisión 2026-12-15.)
- **Dirección:**
  - `--http` exige la dirección (`127.0.0.1:7391` es la sugerida): sin valor por defecto, para que `--http 127.0.0.1:7391` separado por un espacio funcione. (Decisión 2026-12-15.) Una dirección vacía se rechaza.
  - Una dirección que no es de loopback ni de la tailnet (100.64.0.0/10, fd7a:115c:a1e0::/48) se rechaza salvo con `--any-address`.
  - Se comprueba la dirección con la que se escucha de verdad, no solo la pedida.
  - Una petición con cabecera `Origin` (un navegador) se rechaza.
- **Registro:**
  - En stderr, una línea por llamada: tool, código de resultado y duración. Sin argumentos ni textos de error del peer.
  - El token no aparece nunca en la salida, en `--json`, en errores ni en logs. Lo comprueba un test con un secreto centinela.
- **`cflk mcp install --claude|--codex --http <url>`** registra el servidor remoto sin el token en la línea de comandos ni en los ficheros de configuración. El token va en la variable `CFLK_MCP_TOKEN`:
  - Codex: `codex mcp add cflk --url <url> --bearer-token-env-var CFLK_MCP_TOKEN`.
  - Claude Code: `claude mcp add --transport http cflk <url> --header "Authorization: Bearer ${CFLK_MCP_TOKEN}"`, si Claude Code expande la variable en la cabecera. Lo comprueba el test `realcli`. Si no la expande, `--http` para Claude se rechaza con una explicación, y nunca se escribe el token literal.
  - La salida dice que hay que exportar `CFLK_MCP_TOKEN` con el contenido del fichero del token del servidor.
  - Las skills se instalan igual que con stdio.
  - `uninstall` reconoce como suya una registración http con la URL y la variable que escribió `install`. Una URL distinta o una registración ajena se dejan como están, igual que con stdio.
- `serve --http` corre en primer plano hasta Ctrl-C.

**No entra:**
- TLS: la tailnet ya cifra. Fuera de ella, un proxy delante.
- Varios tokens, o tokens por perfil.
- Un servicio que arranque solo (launchd/systemd): cflk no tiene daemon. La guía trae un ejemplo de unidad.

## Criterios de aceptación

### Scenario: Sin token no hay nada
- **Given** `cflk mcp serve --http 127.0.0.1:7391`
- **When** llegan peticiones GET, POST y DELETE sin `Authorization`, con otro token o con una cabecera `Origin`
- **Then** responden 401 (403 si hay `Origin`) y no se ejecuta ninguna tool

### Scenario: Las tools de stdio menos attach
- **Given** el servidor HTTP con `--profile write` y el token
- **When** un cliente lista las tools y llama a `jobs_list`
- **Then** ve las tools de stdio con ese perfil, salvo `jobs_attach`, y la misma respuesta que por stdio

### Scenario: Perfil read por defecto
- **Given** `cflk mcp serve --http …` sin `--profile`
- **When** se listan las tools
- **Then** ninguna cambia nada

### Scenario: Rotar el token
- **Given** un servidor en marcha y un cliente con el token
- **When** ejecuto `cflk mcp token --rotate`
- **Then** la siguiente petición del cliente con el token viejo recibe 401

### Scenario: Dirección pública
- **Given** `--http 0.0.0.0:7391` sin `--any-address`
- **When** arranca
- **Then** se niega y dice por qué

### Scenario: El token no se filtra
- **Given** un token centinela
- **When** ejecuto `mcp install --http` (normal, `--dry-run`, `--json`, y con un `add` que falla y se deshace) y llamo a tools que fallan
- **Then** el centinela no aparece en stdout, stderr, la configuración de Claude Code o de Codex, ni en los logs

### Scenario: Registrar en Codex
- **Given** un servidor HTTP en otro peer
- **When** ejecuto `cflk mcp install --codex --http http://peer:7391/mcp`
- **Then** `codex mcp get cflk` muestra la URL y `CFLK_MCP_TOKEN` como variable del token, y las skills quedan escritas

## Notas técnicas

- Para los tests de `install`, fixtures de `claude mcp get` y `codex mcp get` con registraciones http propias, con otra URL, ajenas, con credenciales enmascaradas, y un reemplazo que falla y se deshace. El formato real lo comprueba el test `realcli`.
