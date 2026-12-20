package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/Autarquico/codeflock/internal/cli"
	"github.com/Autarquico/codeflock/internal/worker/doctor"
)

// peersCheckTimeout bounds how long the doctor waits for the network: it asks
// every peer for its version, and a slow one must not hold the other checks.
const peersCheckTimeout = 20 * time.Second

// checkWithPeers is `cflk doctor`: the checks of this machine and, after them,
// whether the peers it reaches run its minor version.
func checkWithPeers(f *fleet) func(context.Context, bool) ([]doctor.Component, error) {
	return func(ctx context.Context, fix bool) ([]doctor.Component, error) {
		components, err := checkThisMachine(ctx, fix)
		if err != nil {
			return nil, err
		}
		ctx, cancel := context.WithTimeout(ctx, peersCheckTimeout)
		defer cancel()
		peers, err := f.Roster(ctx)
		if err != nil {
			failed := doctor.Component{Name: "peers", Status: doctor.ComponentWarn, Message: "the peers could not be listed: " + err.Error(), Action: "cflk peers"}
			return append(components, failed), nil
		}
		return append(components, peerVersions(peers)), nil
	}
}

// peerVersions is the verdict on the versions of the network: a warning that
// names each peer of another minor version, with what to do about it.
func peerVersions(peers []cli.PeerView) doctor.Component {
	var outdated, actions []string
	for _, p := range peers {
		if !p.Outdated {
			continue
		}
		outdated = append(outdated, fmt.Sprintf("%s runs %s", p.Name, p.Version))
		actions = append(actions, p.Name+": "+p.Problem)
	}
	if len(outdated) == 0 {
		return doctor.Component{Name: "peers", Status: doctor.ComponentOK, Message: "the peers that answer run this minor version"}
	}
	return doctor.Component{
		Name:    "peers",
		Status:  doctor.ComponentWarn,
		Message: "of another minor version, so they only say so: " + strings.Join(outdated, ", "),
		Action:  strings.Join(actions, "; "),
	}
}
