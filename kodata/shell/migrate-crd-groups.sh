#!/bin/sh
set -e

KUBECTL="${KUBECTL:-kubectl}"
NEW_GROUP="w7panel.com"
NEW_VERSION="v1alpha1"
completed=${LEGACY_CRD_MIGRATION_COMPLETED:-false}

migrate_resource() {
    old_resource="$1"
    new_resource="$2"
    api_version="${NEW_GROUP}/${NEW_VERSION}"

    if ! $KUBECTL get crd "${old_resource}" >/dev/null 2>&1; then
        echo "skip ${old_resource}: old CRD not found"
        return 0
    fi

    if ! $KUBECTL get crd "${new_resource}" >/dev/null 2>&1; then
        echo "skip ${old_resource}: new CRD ${new_resource} not found"
        return 1
    fi

    authoritative=false
    case "${old_resource}" in
        appgroups.appgroup.w7.cc) middle_resource=appgroups.w7panel.w7.com ;;
        microapps.microapp.w7.cc) middle_resource=microapps.w7panel.w7.com ;;
        *) middle_resource= ;;
    esac
    if [ -n "$middle_resource" ] && $KUBECTL get crd "$middle_resource" >/dev/null 2>&1; then
        authoritative=true
    fi

    namespaces="$($KUBECTL get "${old_resource}" -A -o json | jq -r '.items[]?.metadata.namespace' | sort -u)"
    if [ -z "${namespaces}" ]; then
        echo "skip ${old_resource}: no objects"
        return 0
    fi

    for namespace in ${namespaces}; do
        names="$($KUBECTL get "${old_resource}" -n "${namespace}" -o json | jq -r '.items[]?.metadata.name')"
        for name in ${names}; do
            case "${name}" in
                longhorn|w7panel-longhorn|w7panel-offline)
                    echo "skip ${old_resource} namespace/${namespace}/${name}: old CRD is not migrated"
                    continue
                    ;;
            esac

            if [ "$authoritative" = true ]; then
                echo "skip ${old_resource} namespace/${namespace}/${name}: intermediate group is authoritative"
                continue
            fi

            if [ "$($KUBECTL get "${old_resource}" "${name}" -n "${namespace}" -o json | jq -r '.metadata.deletionTimestamp // ""')" != "" ]; then
                echo "skip ${old_resource} namespace/${namespace}/${name}: source is deleting"
                continue
            fi

            set -- "$name" -n "$namespace"
            if [ "$new_resource" = appgroups.w7panel.com ]; then
                if [ "$namespace" = default ]; then set -- "$name"; else set -- "w7ns.$namespace.$name"; fi
            fi
            target=$($KUBECTL get "$new_resource" "$@" --ignore-not-found -o json) || exit 1
            if [ -n "$target" ]; then
                echo "skip ${old_resource} namespace/${namespace}/${name}: ${new_resource} already exists"
                continue
            fi

            if [ "$completed" = true ]; then
                echo "skip ${old_resource} namespace/${namespace}/${name}: migration already completed"
                continue
            fi

            echo "migrate ${old_resource} namespace/${namespace}/${name} -> ${api_version}"
            $KUBECTL get "${old_resource}" "${name}" -n "${namespace}" -o json \
                | jq --arg apiVersion "${api_version}" '
                    .apiVersion = $apiVersion
                    | if .kind=="AppGroup" then
                        .metadata.labels["w7panel.com/namespace"]=.metadata.namespace |
                        if .metadata.namespace!="default" then .metadata.name=("w7ns."+.metadata.namespace+"."+.metadata.name) else . end |
                        del(.metadata.namespace)
                      else . end
                    | if .metadata.finalizers then
                        .metadata.finalizers = (.metadata.finalizers | map(
                            if startswith("appgroup.w7.cc/") then sub("^appgroup\\.w7\\.cc/"; "w7panel.com/") else . end
                        ))
                    else . end
                    | del(
                        .metadata.uid,
                        .metadata.resourceVersion,
                        .metadata.generation,
                        .metadata.creationTimestamp,
                        .metadata.managedFields,
                        .metadata.selfLink,
                        .metadata.annotations."kubectl.kubernetes.io/last-applied-configuration"
                    )
                ' \
                | $KUBECTL apply -f -
        done
    done
}

migrate_resource "microapps.microapp.w7.cc" "microapps.w7panel.com"
migrate_resource "appgroups.appgroup.w7.cc" "appgroups.w7panel.com"
migrate_resource "gpuclasses.gpuclass.k8s.io" "gpuclasses.w7panel.com"
