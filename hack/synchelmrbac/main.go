/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

// Command synchelmrbac mirrors the controller-gen ClusterRole rules from
// config/rbac/role.yaml into the Helm chart template that ships to users.
// It is wired into `make manifests` via the sync-helm-rbac target.
//
// Usage: go run ./hack/synchelmrbac [repo-root]
package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/PalenaAI/langfuse-operator/internal/rbacsync"
)

func main() {
	check := flag.Bool("check", false, "report drift without writing; exit non-zero if the chart is out of date")
	flag.Parse()

	root := "."
	if flag.NArg() > 0 {
		root = flag.Arg(0)
	}

	if *check {
		if err := runCheck(root); err != nil {
			fmt.Fprintf(os.Stderr, "synchelmrbac: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("%s is in sync with %s\n", rbacsync.ChartRolePath, rbacsync.GeneratedRolePath)
		return
	}

	changed, err := rbacsync.Sync(root)
	if err != nil {
		fmt.Fprintf(os.Stderr, "synchelmrbac: %v\n", err)
		os.Exit(1)
	}
	if changed {
		fmt.Printf("Updated %s from %s\n", rbacsync.ChartRolePath, rbacsync.GeneratedRolePath)
		return
	}
	fmt.Printf("%s already up to date\n", rbacsync.ChartRolePath)
}

func runCheck(root string) error {
	generated, chart, err := rbacsync.Load(root)
	if err != nil {
		return err
	}
	rendered, err := rbacsync.Render(generated, chart)
	if err != nil {
		return err
	}
	if string(rendered) != string(chart) {
		return fmt.Errorf("%s is out of date; run `make sync-helm-rbac`", rbacsync.ChartRolePath)
	}
	return nil
}
