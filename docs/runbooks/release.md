# Runbook: publicar una release

Code Flock: [autarquico.github.io/codeflock](https://autarquico.github.io/codeflock/).

Spec: [release-installer-site](../specs/release-installer-site.md). Todo lo que sigue es manual salvo lo que
hacen `release.yml` y `pages.yml` una vez empujado el tag. Los pasos 1 a 4 bloquean el tag `v0.2.0`, no los PRs.

Convenciones fijas: principal `release@codefabric`, namespace `codefabric-release`, repo `Autarquico/codeflock`.

## Flujo de una release

Los pasos 1 a 4 se hacen una vez; cada release repite del 5 en adelante.

```mermaid
flowchart TD
    once["1–4 · una vez: clave, install.sh, environment release, Pages"] --> merge
    merge["PR mergeado a main<br/>checks de required-checks.txt en verde"] --> tag["5 · git tag vX.Y.Z y push"]
    tag --> gates{"gates: ¿checks en success<br/>en el commit del tag?"}
    gates -- no --> stop1["release.yml se para"]
    gates -- sí --> build["build: GoReleaser, sin secretos<br/>registra el digest"]
    build --> approve{"sign-publish: ¿el owner aprueba<br/>el environment release?"}
    approve -- no --> stop2["sin publicar"]
    approve -- sí --> sign["tag en main · digest · firma<br/>checksums.txt e install.sh · check.sh"]
    sign --> draft["release en borrador"]
    draft --> verify{"verify-release.sh"}
    verify -- falla --> del["borra el borrador"]
    verify -- ok --> pub["release publicada<br/>(prerelease si el tag lleva -)"]
    pub --> pages["pages.yml: sitio con la versión del tag"]
    pub --> check["6 · verificar a mano"]
    pub --> fleet["peers: install.sh en uno,<br/>cflk peers upgrade --all en los demás"]
    pub -. solo versión estable .-> brew["7 · fórmula de Homebrew"]
```

Orden en el tiempo, de una beta (`v0.8.0-beta.2`):

```mermaid
sequenceDiagram
    actor Owner
    participant Main as main (ci.yml)
    participant Rel as release.yml
    participant Env as environment release
    participant Pages as pages.yml
    participant Peers as peers de la flota

    Owner->>Main: mergea los PRs
    Main-->>Owner: CI en verde en el commit
    Owner->>Rel: git push origin vX.Y.Z
    Rel->>Rel: gates (checks del commit)
    Rel->>Rel: build (GoReleaser)
    Rel->>Env: sign-publish pide aprobación
    Env-->>Owner: deployment pendiente
    Owner->>Env: aprueba (tag y commit esperados)
    Env->>Rel: firma, borrador, verify-release.sh
    Rel-->>Owner: release publicada
    Rel->>Pages: workflow_run completed (success)
    Pages-->>Owner: landing con la versión nueva
    Owner->>Peers: install.sh en un peer
    Owner->>Peers: cflk peers upgrade --all --version vX.Y.Z
    Peers-->>Owner: todos en la versión nueva
    Owner->>Peers: prueba real de la flota, anotada aquí
```

## 1. Generar la clave y custodiarla

```sh
cd "$(mktemp -d)"   # fuera del repo: que ningún git add pueda recoger la clave
ssh-keygen -t ed25519 -N '' -C release@codefabric -f codefabric-release
```

- Usa una máquina de confianza. El secret de GitHub necesita la clave sin passphrase. Para la copia de custodia,
  protégela con `ssh-keygen -p -f <copia>` antes de archivarla (o guárdala en el gestor de contraseñas) y borra
  los ficheros de trabajo al terminar.
- `codefabric-release` (privada) se guarda offline o en el gestor de contraseñas del owner. Es la única copia
  fuera del secret del paso 3. No va al repo, ni a otro secret, ni a otro workflow.
- `codefabric-release.pub` es pública. Se embebe en `install.sh` (paso 2).

## 2. Sustituir el placeholder de `install.sh`

Hasta este paso `install.sh` falla cerrado (sale con 5): la raíz de confianza es un placeholder.

En `install.sh`, entre los marcadores exactos:

```
# BEGIN allowed_signers
release@codefabric namespaces="codefabric-release" ssh-ed25519 PLACEHOLDER
# END allowed_signers
```

reemplaza la línea del medio por:

```
release@codefabric namespaces="codefabric-release" <tipo> <clave en base64>
```

con `<tipo> <clave>` = los dos primeros campos de `codefabric-release.pub` (`ssh-ed25519 AAAA...`). No
toques los marcadores ni el bloque `revoked_keys`. Abre un PR; CI (`installer`) debe quedar en verde y el
placeholder ya no debe existir (`grep -c 'ssh-ed25519 PLACEHOLDER' install.sh` da 0; el comentario de la
línea 10 de `install.sh` menciona la palabra PLACEHOLDER y no cuenta). Mergea antes de etiquetar: el tag
debe apuntar a un commit que ya lleve la clave real, porque `release.yml` verifica contra el `install.sh` de ese commit.

## 3. Environment `release` y su secret

En GitHub, Settings > Environments > New environment, nombre `release`:

- Required reviewers: el owner.
- Deployment branches and tags: regla de tag `v*` (y ninguna rama).
- Desactiva «Allow administrators to bypass configured protection rules» y crea un ruleset de tags `v*` que
  restrinja crear, actualizar y borrar al owner.
- Secret `CF_RELEASE_SIGNING_KEY`: contenido completo de la clave privada `codefabric-release`
  (con las líneas `-----BEGIN/END OPENSSH PRIVATE KEY-----`).

Solo el job `sign-publish` de `release.yml` referencia este environment y este secret; el job
`workflow-policy` de `ci.yml` lo comprueba.

## 4. Activar Pages

Settings > Pages > Source: **GitHub Actions**. `pages.yml` publica el sitio cuando `release` termina bien en un tag `v*`.

## 5. Hacer el tag

Con el commit ya en `main` y todos los checks requeridos de `ci.yml` en verde (`packaging/release/required-checks.txt`), desde el clon del repo `Autarquico/codeflock` (con `origin` apuntando a él):

```sh
git switch main && git pull --ff-only
git tag vX.Y.Z
git push origin vX.Y.Z
```

Un tag con `-` (`v0.2.0-rc.1`) sale como prerelease. `latest` ignora prereleases y no hay fórmula para ellas.

`release.yml` hace, en orden:

1. `gates`: todos los checks de `required-checks.txt` deben estar en `success` en el commit del tag; si no, no sigue.
2. `build`: GoReleaser, sin secretos ni escritura; registra el digest de los tarballs.
3. `sign-publish` (pide la aprobación del owner en el environment `release`): comprueba que el tag está en
   `main` (`tag-in-main.sh`), que el artefacto coincide con el digest del build, escribe y firma
   `checksums.txt` e `install.sh` (`finalize.sh`), verifica contra la raíz embebida en `install.sh` (`check.sh`),
   crea la release en borrador, la verifica tal como quedó publicada (`verify-release.sh`) y solo entonces la publica.
   Si la verificación falla, borra el borrador.

Aprueba el despliegue solo tras comprobar que el tag y el commit son los esperados.

### v0.5.0-beta.1 (la red de peers, sin Controller)

Es la primera release sin Controller ni Worker. El flujo, en orden, con los pasos 1 a 4 ya hechos:

1. La rama de trabajo es `next`. Comprueba antes que la prueba real de la flota está documentada y que
   [retire-controller](retire-controller.md) está al día con `cflk doctor --fix`.
2. Abre el PR `next` → `main` (`gh pr create --base main --head next`). Todos los checks de
   `packaging/release/required-checks.txt` deben quedar en verde en el commit que va a ser el tag. El tag se pone
   sobre `main` después del merge (`tag-in-main.sh` lo exige).
3. `git switch main && git pull --ff-only && git tag v0.5.0-beta.1 && git push origin v0.5.0-beta.1`. Lleva `-`:
   sale como prerelease y `latest` no cambia.
4. `release.yml` se detiene en `sign-publish` esperando la aprobación del environment `release`. Abre el run
   (`gh run list --workflow release.yml --limit 1`), comprueba que el tag y el commit son los esperados y aprueba.
5. Verifica la release publicada (paso 6) en una máquina limpia y en otra con el Controller 0.4 todavía en marcha:
   el instalador sustituye `cflk` y **no** toca el Controller ni el Worker, y `cflk doctor` los lista como avisos.
6. El Controller sigue en marcha hasta que valides la red de peers. Cuando lo hagas, cada máquina ejecuta
   `cflk doctor --fix` y el host del Controller sigue [retire-controller](retire-controller.md).

#### Prueba real de la flota (2026-11-24, `next` en 392d36d)

Con `cflk` de `next` instalado como `~/.local/bin/cflk-next` (y `[cflk_path]` apuntando a él) en un MacBook
(darwin-arm64), omarch01 (linux-amd64) y un Mac mini (darwin-amd64), sobre el repo de pruebas `cflk-sandbox`:

| Paso | Resultado |
| --- | --- |
| `cflk peers` | los tres `reachable` |
| `run --on omarch01` (Claude), `screen`, `send` | ok |
| `pull` (omarch01 → MacBook) y `move --to omarch01` | ok: la conversación y los ficheros sin commit viajan en los dos sentidos |
| `run --on omarch01 --harness codex`, `pull`, `pull --finish`, `clean` | ok: la rama `cflk/<job>` llega al repo sin tocar el checkout |
| `cflk mcp serve`: `tools/list`, `jobs_list` | ok |

Lo que encontró y se arregló en #230:

- Un Job que volvía a un peer donde ya había estado se quedaba en `moving`.
- Claude, arrancado por ssh en un Mac, abría "Not logged in": su login está en el llavero. La guía explica el
  remedio.

Sin probar en la flota:

- moves entre el Mac mini y omarch01: sin ssh entre ellos;
- devolver un Job de Codex al peer del que vino;
- `attach`, `tui` y `cflk mcp install`;
- omarch02.

#### Prueba real de la flota (2026-11-25, v0.5.0-beta.1)

Con `cflk 0.5.0-beta.1` en el MacBook, omarch01 y el Mac mini, y ssh entre todos los pares:

| Paso | Resultado |
| --- | --- |
| ssh omarch01 ↔ Mac mini | ok tras dos ajustes: la clave de omarch01 en el Mac mini, y en Tailscale SSH una regla `accept` para usuarios no root (la `check` por defecto se queda esperando un login en el navegador, y omarch01 recibe las reglas `check` antes que las `accept` aunque la política las ponga en otro orden: se vio con `tailscale debug netmap`; ver la guía) |
| Claude: Job lanzado en omarch01, `move --to mac-mini` desde omarch01 | ok: recuerda la conversación (FALCON) |
| Claude: Job lanzado en el Mac mini, `move --to omarch01` desde el Mac mini | ok: recuerda la conversación (BADGER) |
| `pull --finish` de un Job en el Mac mini, y `clean` en cada peer | ok, cuando el Mac mini tiene `peers` en su config y ssh al MacBook |
| `tui` | ok: lista los Jobs de los tres peers |
| `attach` desde el MacBook (iTerm2) a un Job en omarch01 | ok; se sale con Ctrl+] (con teclado español, cerrando la pestaña). Falló una vez con `CF_PEER_NO_ANSWER`: abrir el ssh a omarch01 tardaba a veces 4–11 s y cflk esperaba 4. El PR de los plazos da 15 s a ssh y a la búsqueda del Job; no se ha vuelto a medir en la flota |
| `cflk mcp install --claude`, y `peers_list` y `jobs_run` desde Claude Code | ok; una registración de la 0.4 hay que quitarla antes a mano |
| `cflk doctor --fix` en los tres | ok: retira el Worker de omarch01 y los binarios `cf`/`cf.prev` |

Lo que encontró, arreglado en v0.8.0-beta.2 (#294–#300):

- `doctor` y la lista de peers ofrecen `claude` con un login caducado: solo miran que exista.
- `cflk ps` sigue listando como `moved` Jobs ya limpiados.
- `mcp install` no sustituye su propia registración de la 0.4.
- `doctor` aún recomienda "un Worker dedicado".
- En el Mac mini, `~/.local/bin` no está en el `PATH` de un shell de login.

Sin probar en la flota: entrar en un Job desde `tui`, `cflk mcp install --codex`, devolver un Job de Codex al peer del que vino, moves entre el MacBook y el Mac mini, y omarch02.

La release publica solo `cflk` para linux y darwin, amd64 y arm64 (`.goreleaser.yaml`); no hay binario `cf`.

Después `pages.yml` construye y despliega el sitio con la versión del tag.

### v0.5.0-beta.2 (paciencia con peers lentos)

Lleva sobre beta.1: el aviso de login de Claude en un Mac por ssh (`claude setup-token`, #233), la doc de la prueba de la flota (#234) y #235 (un comando sobre un Job espera hasta 15 s a los peers, ssh 15 s a conectar, `move --abort`/`--retry` va al peer con `moving`, la guía documenta Ctrl+] para salir del attach, la landing sin «What is not there any more»). Mismo flujo que beta.1 desde el paso 3, con el tag `v0.5.0-beta.2` sobre `main` tras mergear el PR que sube los comandos de instalación a beta.2.

### v0.5.0-beta.3 (login de Claude por sshd, /handto y /workers)

Lleva sobre beta.2:
- **#239:**
  - retira el código del Controller;
  - comprueba el login de Claude tal como lo ve sshd, con `claude auth status` como veredicto, así que un login caducado deja de ofrecerse;
  - `doctor` añade `path:cflk` por ssh, login caducado y `CLAUDE.md` como symlink;
  - `mcp install` reemplaza la registración de la 0.4;
  - arregla `ps` y `clean`: punteros huérfanos, nombres de peer, limpiar Jobs `stopped`;
  - incluye las revisiones interna y de Codex.
- **#240:** `mcp install --claude` vuelve a escribir `/handto` y `/workers` para la 0.5, y reemplaza los de la 0.4.

Mismo flujo que beta.1 desde el paso 3, con el tag `v0.5.0-beta.3` sobre `main` tras mergear el PR que sube los comandos de instalación a beta.3.

### v0.8.0-beta.1 (flota, experimentos y visibilidad en una sola release)

La 0.6 y la 0.7 no se publican sueltas: sin release no hay forma de probarlas en la flota, así que entran juntas en la 0.8. Lleva sobre la 0.5:

- **Limpieza (#242–#246):** issues obsoletos de #141/#156, followups de release de #143, `mcp install` de #141, resto del renombrado de #177 y el código muerto del Controller.
- **Mantener la flota (#247–#254):** la versión en la red y el estado `outdated` (#248), `cflk peers upgrade` (#249), `doctor` con versiones mezcladas (#253), los avisos `[notify]` por ntfy y hook (#250) y el MCP por HTTP (#254).
- **Experimentos (#251, #255–#261):** `pull --finish --pr|--merge` (#255), snapshot y `cflk diff` (#256), `cflk eval` y `pull --finish --eval` (#258, #260), `cflk fork` con y sin conversación (#257, #261).
- **Visibilidad (#259, #262–#271):** tokens por Job (`show`, `ps --json --usage`), cuota en `cflk peers`, `cflk models [status]`, `cflk transcript [--follow]`, `cflk stats` e `history.jsonl`, y el panel de uso del `tui`.

Todo llega en un único PR de integración (`release/v0.8`) que mergea esos PRs en orden y resuelve sus cruces: `created_at` y `base` quedan como cadena RFC 3339 en `job.json` y en la red, `stats` fecha por `created_at`, y los ops nuevos (`usage`, `quota`, `transcript`, `stats`, `snapshot`, `eval`, `fork-*`) solo se hablan entre peers de la misma minor. Mismo flujo que beta.1 desde el paso 3, con el tag `v0.8.0-beta.1` sobre `main`.

#### Prueba real de la flota (plan)

Con la beta instalada en el MacBook y la 0.5 en el resto:

1. **Versiones.** `cflk peers` en el MacBook: omarch01, Mac mini y omarch02 salen `outdated` con su versión y la pista de `install.sh`; `cflk doctor` avisa de los tres. `cflk run --on any` elige solo peers de la 0.8 y `cflk move` a un peer `outdated` se niega sin parar el agente.
2. **Upgrade.** Instalar la beta a mano (`install.sh`) en un peer y, desde el MacBook, `cflk peers upgrade --all --version v0.8.0-beta.1 --dry-run` y luego sin `--dry-run`: los demás quedan en la beta, con un Job vivo en uno de ellos que sigue `running` y responde a `send`, `stop` y `resume`. Un peer con Homebrew se niega con la pista de `brew upgrade`.
3. **Lo pendiente de la 0.5.** Entrar en un Job desde el `tui`; `mcp install --codex` y devolver un Job de Codex a su peer; moves MacBook↔Mac mini y a omarch02; attach con el plazo de 15 s; login caducado, `ps`/`clean`, `/handto` y `/workers`.
4. **Avisos.** `[notify]` con un topic de ntfy en dos peers: un aviso por turno cuando Claude y Codex esperan, `done` y `failed` al acabar, ninguno al hacer `stop` o `move`, un solo `done` con `pull --finish`. `cflk notify test` en cada uno.
5. **MCP por HTTP.** `cflk mcp serve --http <IP de la tailnet>:7391` en el Mac mini; en el MacBook `cflk mcp install --claude --http http://mac-mini:7391/` con `CFLK_MCP_TOKEN` exportado, y Claude Code lista los Jobs de la red. `cflk mcp token --rotate` en el Mac mini corta al cliente.
6. **Experimentos.** `cflk fork` de un Job de Claude a Codex en otro peer y con conversación en el mismo harness; `cflk diff` entre ambos; un `cflk eval --wait` largo que no para al agente; `pull --finish --eval -- make test` que falla y deja el Job `stopped`; `pull --finish --pr` contra `cflk-sandbox` con un PR real y `--merge` en terminal.
7. **Visibilidad.** `cflk show` con la fila `tokens` en un Job de Claude y en uno de Codex; `cflk peers` con la columna `QUOTA` de Codex; `cflk models status` con las páginas de estado reales y `cflk models` con y sin admin key; `cflk transcript --follow` con un `[transcript] share` en el dueño y latencia por debajo de 2 s; `cflk stats --by peer`; colores y panel de uso del `tui` en una terminal real.

Lo que se haga se anota aquí con fecha y el commit, como en la 0.5. Tras la prueba, `v0.8.0`.

#### Prueba real de la flota (2026-12-17, v0.8.0-beta.1 en d3054d8)

Con `cflk 0.8.0-beta.1` en el MacBook, omarch01, el Mac mini y omarch02, instalado con `install.sh` en los cuatro antes de empezar, y `cflk-sandbox` como repo de prueba:

| Paso | Resultado |
| --- | --- |
| 1. Versiones | no probado: los cuatro ya estaban en la beta. `cflk peers` da los cuatro `reachable` con VERSION y QUOTA |
| 2. Upgrade | solo `peers upgrade --all --version v0.8.0-beta.1 --dry-run`: «already 0.8.0-beta.1» en los cuatro. Sin probar el upgrade real ni la negativa de Homebrew |
| 3. Moves | ok, recordando la conversación: Claude omarch01 → omarch02, Mac mini → MacBook → Mac mini; Codex omarch01 → omarch02 → omarch01 (devuelto a su peer). Codex en el Mac mini falla por su login (#283); en omarch02 se para en la revisión de hooks (#284) |
| 3. `mcp install --codex` | registra el servidor, la skill y `tool_timeout_sec`, pero Codex no puede llamar a las herramientas sin aprobación (#285) |
| 3. `ps` y `clean` | ok: sin registros `moved` huérfanos; `clean` protege commits sin guardar y da el comando del peer dueño. Un Job `failed` no se puede limpiar |
| 4. Avisos | ok con ntfy en omarch01 y omarch02: `notify test`, un `waits` por turno en Claude y Codex, nada al `stop` ni al `move`, un `done` con `pull --finish`, `failed` al matar el agente |
| 5. MCP por HTTP | ok con el servidor en omarch01 y el cliente en el MacBook: Claude Code lista los Jobs y `token --rotate` lo corta con 401. En el Mac mini, el firewall de macOS deja sin respuesta las conexiones por la tailnet (#286) |
| 6. Experimentos | ok: fork Claude → Codex en otro peer y con conversación al MacBook; `diff` entre ambos y `--patch`; `eval --wait` de 25 s sin parar al agente; `pull --finish --eval -- make test` que falla deja el Job `stopped`; `--pr` (cflk-sandbox#1) y `--merge` en terminal (cflk-sandbox#2) |
| 7. Visibilidad | ok: `tokens` en `show` para Claude y Codex; QUOTA de Codex en `peers`; `models status` con las páginas reales y `models` sin admin key (`unsupported`); `transcript --follow` desde otro peer con la respuesta a ~1,4 s del `send`; `stats --by peer` |

Lo que encontró, sin arreglar todavía:

- #283: se ofrece Codex sin login; un `run` acaba en `CF_PEER_NO_ANSWER` y deja `jobs/<id>.start`.
- #284: Codex se para en «Hooks need review» si el peer tiene `~/.codex/hooks.json`.
- #285: `mcp install --codex` deja herramientas que Codex no puede usar sin aprobación.
- #286: `mcp serve --http` en un Mac con el firewall de aplicaciones activo.
- Menores: un Job `failed` no se puede limpiar; tras `move` o `resume` el Job sigue `running` hasta el siguiente turno; `move` imprime el Job de antes; `transcript --follow` repite el mensaje del usuario; `show` y `ps` usan el hostname (`Mac-mini`) y `peers` el nombre configurado (`mac-mini`); `stats` agrupa 4 Jobs sin dueño como `unknown`.

Sin probar en la flota: el `tui` (entrar en un Job, colores, panel de uso), `attach` con el plazo de 15 s, `/handto` y `/workers`, un login caducado y `models` con admin key.

#### Repetición con v0.8.0-beta.2 (2026-12-17, 090b587)

`install.sh` en omarch02 y `cflk peers upgrade --all --version v0.8.0-beta.2` (primero con `--dry-run`) para los otros tres: los cuatro en la beta.2. Así quedó probado el upgrade real del paso 2; Homebrew sigue sin probar.

| Hallazgo | Resultado |
| --- | --- |
| #283 | ok: `peers` ya no ofrece Codex en el Mac mini; `run --on mac-mini --harness codex` se niega al momento con `CF_HARNESS_UNAVAILABLE` «codex sin login» y no deja `.start` |
| #284 | ok: Job de Codex en omarch02 (con `hooks.json`) arranca sin diálogo; tras omarch02 → omarch01 → omarch02 el primer `send` llega y recuerda la conversación |
| #285 | ok: con `mcp install --codex` en omarch01, un Job de Codex llama a `peers_list` sin aprobación (solo las herramientas de lectura van aprobadas) |
| #286 | `doctor` en el Mac mini avisa (`firewall`, con la orden `sudo`). Sin probar que la orden abra la conexión: necesita sudo en el Mac |
| Menores | ok: `clean` de un Job `failed`; `waiting` tras `move` (también 8 s después); `move` imprime el Job nuevo; `transcript --follow` sin duplicados; un Job nuevo en el Mac mini sale `mac-mini`; `stats --by peer` sin grupo `unknown` |

Queda: los registros anteriores al arreglo conservan el nombre con mayúsculas (`Mac-mini`); `clean --force` de un Job de otro peer se niega y da el `ssh … cflk clean` del dueño; los `.start` huérfanos de antes del arreglo siguen en disco.

#### Pruebas restantes (2026-12-18, v0.8.0-beta.2)

Desde omarch02, con un Job de Claude en omarch01 y el MacBook:

| Paso | Resultado |
| --- | --- |
| `tui` | ok: lista los Jobs de los cuatro peers con colores de 24 bits; la cabecera da la cuota por peer y su antigüedad, el detalle los tokens por modelo; `a` entra en el Job, se le escribe y Ctrl+] vuelve al `tui` |
| `attach` desde el MacBook | ok, Ctrl+] sale con 0. El plazo de 15 s no se ejercitó: ssh conectó en 0,15 s |
| `/handto omarch02` | ok: con la sesión vacía se niega; con trabajo lanza el Job y este hace el commit pedido |
| Login caducado | ok, simulado en omarch02 con `CLAUDE_CONFIG_DIR` y credenciales falsas caducadas: `doctor` da `fail` y `peers` deja de ofrecer claude. No probado por sshd en un peer remoto |
| `/workers` en el MacBook | falla: da los otros tres peers `unreachable` |

`/workers` lanza `cflk peers` y `cflk ps` a la vez. En macOS, varias resoluciones simultáneas de nombres cortos (`omarch01`, del `peers` del config) por el DNS de Tailscale pierden alguna y la repiten a los 5 s, más que los 4 s que tiene cada peer. Además, la fila propia de `cflk peers` buscaba los harnesses con el PATH de quien lo lanza: desde uno sin `/opt/homebrew/bin` desaparecía codex. Los dos se arreglan en la beta.3.

Sin probar: `cflk models` con admin key y `mcp serve --http` en el Mac mini (falta la regla del firewall, #286).

### v0.8.0-beta.3 (peers del config por su nombre MagicDNS)

Lleva sobre beta.2:
- un peer del config con nombre corto que es un nodo de la tailnet del mismo usuario se marca por su nombre MagicDNS (`-o HostName=…`), con su alias para el `~/.ssh/config` y `known_hosts` (`-o HostKeyAlias=…`). Si el `~/.ssh/config` ya le pone `HostName`, `HostKeyAlias` o un proxy, se respeta;
- la fila propia de `cflk peers` busca los harnesses con el PATH del shell de login, como `cflk peer`.

Mismo flujo que beta.1 desde el paso 3, con el tag `v0.8.0-beta.3` sobre `main`.

#### Repetición con v0.8.0-beta.3 (2026-12-18, 3583c99)

`install.sh` en omarch02 y `cflk peers upgrade --all --version v0.8.0-beta.3` para los otros tres: los cuatro en la beta.3. En el MacBook, tras `cflk mcp install --claude --profile write`:

| Paso | Resultado |
| --- | --- |
| `cflk peers` y `cflk ps` a la vez | ok: ningún peer `unreachable` en 5 de 5 |
| fila propia con `PATH=/usr/bin:/bin` | ok: `claude`, `codex` |
| `/workers` desde Claude Code | ok: los cuatro `reachable` en 0.8.0-beta.3, con sus Jobs y cuotas |

Sigue sin probar: `cflk models` con admin key, `mcp serve --http` en el Mac mini tras la regla del firewall (#286) y Homebrew (tras el tag `v0.8.0`).

### v0.8.0-beta.4 (firma ad hoc en macOS y regla del cortafuegos)

Hallado al probar `mcp serve --http` en el Mac mini (Intel, macOS 15.8.3) con la beta.3 y la regla de #286 puesta: por la IP de Tailscale la conexión se cortaba, aunque `--listapps` decía `Allow incoming connections`. Un servidor de Python en la misma IP sí respondía.

- El binario darwin/amd64 iba sin firmar (el enlazador de Go solo firma arm64), y para un binario sin firma la regla no sirve.
- Una regla vale solo para el binario exacto para el que se añadió. Se comprobó poniendo otro binario firmado en la misma ruta: la conexión se queda colgada y `--listapps` sigue diciendo `Allow`. `--add` solo no la renueva; `--remove` y luego `--add`, sí.
- PR #307: `install.sh` y `cflk upgrade` firman ad hoc. `doctor` y `serve --http` comprueban una regla que dice permitir conectándose a sí mismos fuera de loopback, y dan los dos comandos.

#### Repetición con v0.8.0-beta.4 (2026-12-19, 0f7ee4b)

`install.sh` en omarch02 y `cflk peers upgrade --all --version v0.8.0-beta.4` para los otros tres. omarch01 dio `CF_PEER_NO_ANSWER` y se actualizó al reintentarlo solo.

| Paso | Resultado |
| --- | --- |
| firma en el Mac mini tras `peers upgrade` | sin firmar: lo instaló el `cflk upgrade` de la beta.3, que aún no firma; `install.sh` de la beta.4 lo dejó `Signature=adhoc` |
| `doctor` con la regla del binario anterior | ok: `firewall warn` con `--remove` y `--add` |
| `--remove` y `--add` (el usuario, con sudo) y luego `doctor` | ok: sin aviso |
| `mcp serve --http 100.73.188.38:7391` desde omarch02 | ok: sin aviso al arrancar; 401 sin token; `initialize` con token responde `0.8.0-beta.4` |

Sigue sin probar: `cflk models` con admin key y Homebrew (tras el tag `v0.8.0`). Desde la beta.4, tras cada actualización de un Mac con el cortafuegos activo hay que renovar la regla (`docs/guide/mcp.md`).

## 6. Verificar una release a mano

Con la release ya publicada:

```sh
curl -fsSL https://github.com/Autarquico/codeflock/releases/download/vX.Y.Z/install.sh | CFLK_VERSION=vX.Y.Z sh
```

Para revisar antes de ejecutar y comprobar las firmas sin instalar:

```sh
repo=/ruta/al/checkout-en-el-commit-del-tag   # raíz de confianza: nunca el install.sh descargado
d=$(mktemp -d) && cd "$d"
for f in install.sh install.sh.sig checksums.txt checksums.txt.sig; do
  curl -fsSLO "https://github.com/Autarquico/codeflock/releases/download/vX.Y.Z/$f"
done
"$repo/packaging/release/verify-asset.sh" checksums.txt "$repo/install.sh"
"$repo/packaging/release/verify-asset.sh" install.sh "$repo/install.sh"
```

El conjunto completo se comprueba, con el mismo `repo=` definido arriba, con
`"$repo/packaging/release/verify-release.sh" vX.Y.Z "$repo/install.sh"`
(necesita `gh`; el segundo argumento es el `install.sh` del repo, no el descargado).
`verify-asset.sh` sale con 5 si la firma no verifica. `verify-release.sh` y `check.sh` salen con 1 en cualquier
fallo (inventario, versión, firma, checksum de un archivo) y con 2 si se usan mal: cualquier salida distinta de 0 =
no instales.

## 7. Publicar la fórmula de Homebrew

CI no tiene token del tap; es un paso humano. Si `autarquico/homebrew-tap` no existe, créalo (repo público con
una carpeta `Formula/`).

```sh
repo=/ruta/al/checkout-en-el-commit-del-tag   # raíz de confianza: nunca el install.sh descargado
f=$(mktemp -d)
gh release download vX.Y.Z -R Autarquico/codeflock -p 'checksums.txt*' --dir "$f"
"$repo/packaging/release/brew-formula.sh" "$f/checksums.txt" "$repo/install.sh" vX.Y.Z > "$f/codeflock.rb"
echo "$f/codeflock.rb"
```

`checksums.txt` y `checksums.txt.sig` deben estar juntos; `$repo/install.sh` es el del repo en el commit del tag,
nunca el de la release (tras una revocación, ver §8). El script
verifica la firma antes de leer nada y rechaza versiones con sufijo, plataformas que faltan o repetidas, y una
cabecera distinta de `vX.Y.Z`. No emite nada si falla.

Después, en el tap. `brew audit` e `install` resuelven la fórmula desde el tap instalado, así que se trabaja
dentro de ese checkout para probar el fichero recién copiado:

```sh
rb=/ruta/absoluta/al/codeflock.rb   # la que imprimió el bloque anterior
brew tap autarquico/tap
brew trust --formula autarquico/tap/codeflock   # los Homebrew recientes no cargan fórmulas de un tap sin confianza
cd "$(brew --repository autarquico/tap)"
cp "$rb" Formula/codeflock.rb
brew audit --strict --online autarquico/tap/codeflock
brew install autarquico/tap/codeflock && brew test autarquico/tap/codeflock
git add Formula/codeflock.rb
```

Ese bloque deja la fórmula en el índice y no hace commit ni push. Después, un único commit:

- **Versión normal:** `git commit -m "codeflock X.Y.Z" && git push`.
- **La primera vez tras el rename (la primera versión estable):** en ese mismo commit, sin ningún commit previo solo con la fórmula, se borra `Formula/codefabric.rb` y se copia `packaging/homebrew/formula_renames.json` a la raíz del tap, para que
`brew upgrade` de quien tenga `codefabric` instale `codeflock` (ver `packaging/homebrew/README.md`). El índice
tiene que incluir los tres cambios:

```sh
repo=/ruta/al/checkout-en-el-commit-del-tag
git rm Formula/codefabric.rb
cp "$repo/packaging/homebrew/formula_renames.json" formula_renames.json
git add Formula/codeflock.rb formula_renames.json
git status --short   # A codeflock.rb, D codefabric.rb, A formula_renames.json
git commit -m "codeflock X.Y.Z" && git push
```

Para probar la migración en un Mac que tenga `codefabric`, actualiza solo esa fórmula: `brew upgrade` sin nombre actualiza todo lo instalado.

```sh
brew update && brew upgrade codeflock
brew link codeflock    # tras migrar desde codefabric puede quedar sin enlazar
brew test codeflock
```

### v0.8.0 (2026-12-19, 743d355)

- `brew audit --strict --online` rechazó la línea `version`, que sobraba porque Homebrew la saca de la URL. Se quitó de la fórmula publicada (tap a8d2ea0) y de `packaging/homebrew/codeflock.rb.tmpl`.
- En el MacBook (arm64), con `codefabric` 0.2.0: tras `brew update` y `brew upgrade`, Homebrew migró `codefabric` a `codeflock` e instaló la 0.8.0. `codeflock` quedó sin enlazar; tras `brew link codeflock`, `brew test` pasa y `/opt/homebrew/bin/cflk version` da 0.8.0. Ese Mac tiene además `~/.local/bin/cflk`, que va antes en el PATH.
- Flota: `install.sh` en omarch02 y `cflk peers upgrade --all --version v0.8.0`; los cuatro en 0.8.0. El Mac mini, firmado ad hoc por `cflk upgrade`; su regla del cortafuegos hay que renovarla, como tras cada actualización.

## 8. Rotación y revocación de la clave

- **Rotación** (sin sospecha de compromiso): genera la clave nueva (paso 1), añade su línea a
  `allowed_signers` en `install.sh` junto a la anterior, actualiza el secret y haz release. Cuando las
  versiones firmadas con la anterior ya no hagan falta, quita su línea.
- **Revocación** (clave comprometida): añade la clave pública, en una línea (`<tipo> <clave>`), dentro del
  bloque `# BEGIN revoked_keys` / `# END revoked_keys` de `install.sh` y retírala de `allowed_signers`. Mergea por
  PR, rota el secret de `release` y publica una release nueva. Todos los verificadores (`install.sh`,
  `check.sh`, `verify-asset.sh`, `brew-formula.sh`) pasan `-r revoked_keys`, así que lo firmado con esa clave deja de
  verificar con el `install.sh` nuevo. Un `install.sh` antiguo descargado antes no se entera: avisa a los usuarios. Revisa también la fórmula ya
  publicada en `autarquico/homebrew-tap`: vuelve a derivarla con `brew-formula.sh` usando el `install.sh` de `main`
  como TRUST; si falla, republícala desde la release nueva.
- `latest` no está firmado (la redirección de `releases/latest`): quien pueda alterarla puede servir una
  release anterior, firmada y válida. Se acepta hasta que haya canales firmados; fijar `CFLK_VERSION` lo evita.

## Trazabilidad: scenario a test o job

Los tests viven en `packaging/release/test/` (`make test-installer`; el job `installer` de `ci.yml` los ejecuta
e imprime `--- PASS: TestScenario_*`).

| Scenario de la spec | Tests (`TestScenario_...`) | Job |
|---------------------|----------------------------|-----|
| Instalación verificada | `VerifiedInstall`, `InstallTarget_*`, `LatestVersion_*`, `PortableAwk_*`, `VerifiedInstall_replacesPreviousBinary`, `_hintsWhenDirNotOnPath`, `_armLinux`, `_darwinArm64`, `_darwinAmd64`, `_realBinary` (`installer_test.sh`) | `installer` (`ci.yml`) |
| Firma o checksum inválidos | `BadSignatureOrChecksum_tamperedChecksums`, `_signedByOtherKey`, `_archiveShaMismatch`, `_missingSignature`, `_revokedKey`, `_wrongPrincipal`, `_wrongNamespace`; endurecimiento en `Hardening_*` (`installer_test.sh`) | `installer` |
| Cabecera de otra versión | `HeaderOtherVersion` (`installer_test.sh`) | `installer` |
| Plataforma no soportada | `UnsupportedPlatform_freebsd`, `_unknownArch` (`installer_test.sh`) | `installer` |
| Placeholder sin clave | `Placeholder` (`installer_test.sh`) | `installer` |
| Puertas de la release | `ReleaseGates_*` (`gates_test.sh`: `require-checks.sh` y `tag-in-main.sh`) | `gates` y `sign-publish` (paso «tag must point into main») de `release.yml`; `installer` ejecuta los tests |
| Conjunto publicado | `PublishedSet_*` (`published_test.sh`: `check.sh` y `verify-release.sh`) | `sign-publish` de `release.yml` (`check.sh`, `verify-release.sh`); `installer` ejecuta los tests |
| Fórmula derivada | `FormulaDerivada_valid`, `_validWithoutExplicitVersion`, `_invalidSignature`, `_tamperedChecksums`, `_suffixedVersion`, `_suffixedRequestedVersion`, `_missingPlatform`, `_duplicatedPlatform`, `_invalidDigest`, `_headerVersionMismatch` (`brew_test.sh`) | `installer` |
| Sitio desde la release | `TestScenario_SitioDesdeLaRelease` (nombre de los jobs): tests unitarios de `site/scripts`, build, comandos de instalación (sin publicar en PRs, con el tag en la release), axe (serious/critical) sobre la landing y una página de docs | `site` de `site.yml` (en PRs) y `build` de `pages.yml` (en la release) |

Lo que no se ha ejercitado con una release real: la firma con la clave del owner, el environment `release` y el
despliegue de Pages. La cadena completa solo se ha probado con una clave efímera de tests.
