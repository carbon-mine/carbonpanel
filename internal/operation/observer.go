// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package operation

import (
	"context"
	"errors"
	"strings"
	"time"

	"carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/docker"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
)

type dockerObserver struct {
	resolve NodeResolver
}

// NewDockerObserver adapts a Docker client to recovery's observation interface.
func NewDockerObserver(client *docker.Client) Observer {
	return NewNodeDockerObserver(func(context.Context, string) (*docker.Client, error) { return client, nil })
}

// NodeResolver resolves the Docker client responsible for a server's assigned
// node. It must return an error when the node cannot be reached so recovery
// keeps the lock instead of observing the wrong daemon.
type NodeResolver func(ctx context.Context, serverID string) (*docker.Client, error)

// NewNodeDockerObserver adapts a node-aware client locator to recovery's
// observation interface. A server on a remote node must be observed through
// that node's daemon; the controller's local daemon reports it as absent.
func NewNodeDockerObserver(resolve NodeResolver) Observer {
	return &dockerObserver{resolve: resolve}
}

func (d *dockerObserver) clientFor(ctx context.Context, serverID string) (*docker.Client, error) {
	if d == nil || d.resolve == nil {
		return nil, errors.New("no container observer is configured")
	}
	cli, err := d.resolve(ctx, serverID)
	if err != nil {
		return nil, err
	}
	if cli == nil || cli.GetDockerClient() == nil {
		return nil, errors.New("docker client is not configured for the server's node")
	}
	return cli, nil
}

func (d *dockerObserver) Observe(ctx context.Context, serverID, _ string) (Observed, error) {
	cli, err := d.clientFor(ctx, serverID)
	if err != nil {
		return Observed{}, err
	}
	summary, err := cli.ResolveContainer(ctx, serverID)
	if err != nil && !errors.Is(err, docker.ErrContainerNotResolved) {
		return Observed{}, err
	}
	nodeID, generation := cli.NodeEndpoint()
	observed := Observed{NodeID: nodeID, EndpointGeneration: generation, Daemon: cli}
	if err == nil {
		observed.Exists = true
		observed.Running = summary.State == "running"
		observed.ContainerID = summary.ID
	}
	return observed, nil
}

func observeInterrupted(ctx context.Context, observer Observer, op db.ServerOperation, verdict bindingVerdict) (Observed, error) {
	if !uncertainStop(op) {
		return observer.Observe(ctx, op.ServerID, op.ContainerID)
	}
	// Generic observations may come from a replacement found by label or
	// name, and Running=false does not distinguish paused from exited.
	d, ok := observer.(*dockerObserver)
	if !ok || strings.TrimSpace(op.ContainerID) == "" {
		return Observed{}, errors.New("cannot inspect the recorded container ID")
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cli, err := d.clientFor(ctx, op.ServerID)
	if err != nil {
		return Observed{}, err
	}
	nodeID, generation := cli.NodeEndpoint()
	binding := verdict.binding
	if verdict.local || localNodeBinding(binding.NodeID) {
		if nodeID != "" || (op.EndpointGeneration != 0 && op.EndpointGeneration != binding.EndpointGeneration) {
			return Observed{}, errors.New("cannot confirm the local stop endpoint")
		}
	} else if nodeID != binding.NodeID || generation == 0 || generation != binding.EndpointGeneration || generation != op.EndpointGeneration {
		return Observed{}, errors.New("cannot confirm the recorded stop endpoint")
	}
	observed := Observed{NodeID: nodeID, EndpointGeneration: generation, Daemon: cli}
	if err := checkDaemon(ctx, op, binding, observed); err != nil {
		return Observed{}, err
	}
	// ObserveContainer infers a missing ID and folds created, dead and
	// removing into stopped. Only the raw inspect can prove this exit.
	result, err := cli.GetDockerClient().ContainerInspect(ctx, op.ContainerID, client.ContainerInspectOptions{})
	if err != nil {
		return Observed{}, err
	}
	state := result.Container.State
	if result.Container.ID != op.ContainerID || state == nil || state.Status != container.StateExited ||
		state.Running || state.Paused || state.Restarting || state.Dead {
		return Observed{}, errors.New("exit of the recorded container is not confirmed")
	}
	observed.Exists, observed.ContainerID = true, result.Container.ID
	return observed, nil
}
