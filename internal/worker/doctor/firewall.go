package doctor

import (
	"context"

	"github.com/Autarquico/codeflock/internal/support/appfirewall"
)

// firewall warns when the macOS firewall is on and would turn away the
// connections to this cflk: `cflk mcp serve --http` would receive nothing. Off
// macOS, or if the firewall cannot be read, there is nothing to say.
func (d *Doctor) firewall(ctx context.Context) (Component, bool) {
	exe, err := appfirewall.Executable()
	if err != nil || !appfirewall.Blocks(ctx, d.o.GOOS, d.o.Firewall, d.o.FirewallProbe, exe) {
		return Component{}, false
	}
	return Component{
		Name: "firewall", Status: ComponentWarn,
		Message: "el cortafuegos de macOS está activo y no permite conexiones entrantes a este cflk (" + exe + "), o su regla es de un binario anterior (hay que renovarla tras cada actualización): `cflk mcp serve --http` no recibirá nada",
		Action:  appfirewall.Fix(exe),
	}, true
}
