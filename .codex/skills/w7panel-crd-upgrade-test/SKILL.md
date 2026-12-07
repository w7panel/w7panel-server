---
name: w7panel-crd-upgrade-test
description: Test W7Panel CRD notices and cleanup through a disposable Helm app on a test cluster. Use for install, upgrade, and uninstall CRD regression checks in w7panel-server and w7panel-ui.
---

# W7Panel CRD upgrade test

Use `kodata/charts/crd-notice-smoke` as the fixture. Its 4 CRDs exercise the collapsed install list; Alpha's `spec.note` field is the only intended v0.2.0 schema change. Read the chart README and this repository's AGENTS.md before changing or deploying anything.

1. Confirm the target kubeconfig and cluster server, and verify that no `crd-notice-smoke` AppGroup, Helm release, CRD, or CR remains. Never reuse an existing business release or CRD.
2. Prepare two ZIP archives with files at ZIP root, including `Chart.yaml` and `crds/`. For v0.1.0, copy the fixture to a temporary directory, change Chart version/appVersion to 0.1.0, and remove Alpha `spec.note`. Use the checked-in fixture as v0.2.0. Run `helm lint` and `helm template --include-crds` on both. The panel's ZIP loader requires `Chart.yaml` at ZIP root.
3. Expose the archives and separate ZPK info JSON responses to the panel server. Each response needs `data.manifest` with application `type: helm`, `identifie: crd-notice-smoke`, and `platform.helm: {}`, plus `data.version.name`, `data.zip_url`, and `data.info_url`. A temporary ConfigMap mounted into a disposable nginx Pod and ClusterIP Service works when the cluster cannot reach a local HTTP server. Verify from the panel Pod that both URLs return before opening the UI.
4. Use `$browser-use` with the logged-in 218 page. Record the target tab ID and switch to it before every browser action; check `page_info()` after each click because the browser daemon shares its current tab with other tasks. Open `/app/store-install?path=<v1 info URL>`, confirm the warning lists 3 of 4 CRDs by default and expands to 4, then install. Verify the Helm release, AppGroup, and 4 CRDs. Create one Alpha CR labeled `w7.cc/group-name: <release name>` to test owned-resource deletion.
5. Open `/app/store-install?path=<v2 info URL>&releasename=<release name>`. Confirm only Alpha appears in the update warning; update and verify Helm revision and the live Alpha schema. An unchanged chart should show no CRD warning.
6. Use the app list's delete flow. Confirm the 3 fixed checkboxes are checked and disabled; the CRD checkbox is checked and enabled. Test the chosen branch: checked must remove the owned CR and 4 CRDs; unchecked must leave them while removing the app. Verify by Kubernetes API, not only the success toast.
7. Clean up only resources bearing the fixture names, including the temporary HTTP Pod, Service, ConfigMap, Helm release, AppGroup, CR, and CRDs. Report any cleanup failure explicitly. Do not force-remove finalizers or delete unrelated resources.

Keep temporary ZPK responses, ZIPs, and cluster fixture resources out of Git. Commit only reusable chart or skill changes if the task asks for them. Publishing server code is a separate step and follows AGENTS.md.
