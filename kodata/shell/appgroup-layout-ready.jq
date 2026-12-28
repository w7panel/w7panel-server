.spec.scope=="Cluster" and
  ($ARGS.named.requireNetworkStatus != true or .metadata.annotations["w7panel.com/domains-migration-complete"]=="true") and
  .metadata.annotations["w7panel.com/legacy-crd-migration-complete"]=="true" and
  any(.spec.versions[]?; .name=="v1alpha1" and .served and
    (.schema.openAPIV3Schema.properties |
      (.spec.required // [] | index("info")!=null) and .spec.properties.install.type=="object" and
      .spec.properties.scheduling.type=="object" and
      (.status.properties | .install.properties.id.type=="string" and .install.properties.version.type=="string" and
        (.install.properties | .items==null and .job.type=="object" and .job.properties.name.type=="string" and .job.properties.namespace.type=="string") and
        # Additive fields require the final CRD before serving, but no conversion of stored AppGroups.
        ($ARGS.named.requireNetworkStatus != true or
          (.network.properties | .domains.type=="array" and .domains.items.type=="string" and .defaultDomain.type=="string")) and
        .runtime.properties.items.type=="array" and .version==null and .deployInfo==null) and
      .spec.properties.version==null and .spec.properties.resourceLimits==null))
