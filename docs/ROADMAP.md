# Hoja de ruta — Code Flock (red de peers)

Desde la 0.5 Code Flock es una red de peers iguales sobre Tailscale, ssh, tmux y git, sin Controller ni daemon (ver [la spec de la red de peers](specs/p2p-peers.md)). Lo que dependía del Controller (scheduler, Projects, Tasks, Workflows, Environments, secretos centralizados, presupuestos, auditoría central) se descartó el 2026-11-25: sus specs están en [`specs/archive/`](specs/archive/) como `abandoned`. La [especificación técnica](codefabric-spec.md) describe el producto con Controller y se conserva como registro histórico.

## v0.8.0 — una sola release

Lo que estaba repartido entre la 0.5 final, la 0.6, la 0.7 y la 0.8 sale junto en la 0.8.0: sin release no se puede probar en la flota, y los peers solo se hablan dentro de la misma minor. El código está hecho, y la prueba en la flota con la beta.1 y su repetición con la beta.2 están hechas ([runbook](runbooks/release.md)); falta lo que quedó sin probar y etiquetar.

### Cerrar la red de peers (#222)

- **Fallos de la prueba de la flota** ([runbook](runbooks/release.md), «Prueba real de la flota»): el chequeo de login de Claude ignora que haya caducado; registros `moved` huérfanos en `ps`; `cflk mcp install` no sustituye su propio registro de la 0.4; el texto «Worker dedicado» de `doctor`; `~/.local/bin` fuera del PATH de ssh en un Mac (que `doctor` lo avise); el aviso de `doctor` sobre el symlink de `CLAUDE.md`; `cflk clean` remoto responde `CF_NOT_FOUND` aunque `show` encuentra el Job; un Job parado no se puede limpiar.
- **Terminar la retirada:** borrar el código muerto (`internal/domain/{lease,project,workflow,plan,task}.go`, `internal/worker/host` si solo lo usan tests) y lo que queda de #177.
- **Probar en la flota lo que falta:** entrar en un Job desde `tui`, `cflk mcp install --codex`, devolver un Job de Codex, moves entre los dos Macs, omarch02.

### Mantener la flota

- Versiones en la red: los peers hablan solo dentro de la misma minor, y uno de otra sale `outdated` ([peer-versions](specs/peer-versions.md)).
- `cflk peers upgrade [peer|--all]` con la misma verificación de firma que `install.sh` ([binary-distribution-upgrade](specs/binary-distribution-upgrade.md)).
- Avisos por ntfy o un hook cuando un Job espera, termina o falla ([notifications-integrations](specs/notifications-integrations.md)).
- `cflk mcp serve --http` con token ([mcp-http](specs/mcp-http.md), cierra #143).

### Experimentos sin Controller

- Snapshot de un Job vivo, `cflk fork` (con o sin la conversación, a otro peer o harness) y `cflk diff` ([fork-compare](specs/fork-compare.md)).
- `cflk eval` sobre un snapshot, en un worktree aparte del peer dueño, y `pull --finish --eval` ([evaluators](specs/evaluators.md)).
- `pull --finish --pr`/`--merge` con `gh` en el checkout del usuario ([promote](specs/promote.md)).

### Visibilidad

- Tokens por Job ([usage-attribution](specs/usage-attribution.md)), cuota por peer ([provider-openrouter-google-harness-quota](specs/provider-openrouter-google-harness-quota.md)), `cflk models` ([provider-anthropic-openai](specs/provider-anthropic-openai.md)) y un panel de uso en el tui ([models-tui](specs/models-tui.md)).
- `cflk transcript` ([run-insights](specs/run-insights.md)) y `cflk stats` ([analytics-history](specs/analytics-history.md)).

## Después

- Adaptadores de OpenCode y Pi, con export y resume de la sesión para que `move` funcione ([opencode-pi-adapters](specs/opencode-pi-adapters.md)).
- Entrada estructurada de Codex, solo si su `notify` no ve las preguntas ([codex-structured-input](specs/codex-structured-input.md)).
- Uso y estado de OpenRouter y Google, que la 0.8 deja fuera ([provider-openrouter-google-harness-quota](specs/provider-openrouter-google-harness-quota.md)).

Las specs de la 0.8 están reescritas para la red de peers. La de entrada estructurada de Codex sigue escrita para el Controller y lleva al principio la versión p2p que hay que escribir antes de implementarla. La de OpenCode y Pi no depende del Controller; le falta pedir el export y el resume de la sesión.
