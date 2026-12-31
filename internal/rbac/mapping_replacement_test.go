// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package rbac

import "testing"

func TestReplaceNodeDaemonRequiresScopedUpdate(t *testing.T) {
	p := ProcedurePermissions["/carbonpanel.v1.NodeService/ReplaceNodeDaemon"]
	if p.Resource != ResourceNodes || p.Action != ActionUpdate || p.ObjectIDField != "id" {
		t.Fatal(p)
	}
	e := newTestEnforcer(t, false)
	if err := e.SetPermissionsForRole("user", []Permission{{Resource: ResourceNodes, Action: ActionRead, ObjectID: "*"}, {Resource: ResourceNodes, Action: ActionUpdate, ObjectID: "mine"}}); err != nil {
		t.Fatal(err)
	}
	mustEnforce(t, e, []string{"user"}, p.Resource, p.Action, "other", false)
	mustEnforce(t, e, []string{"user"}, p.Resource, p.Action, "mine", true)
}
