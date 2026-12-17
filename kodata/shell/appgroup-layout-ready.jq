.spec.scope=="Cluster" and .metadata.annotations["w7panel.com/legacy-crd-migration-complete"]=="true" and
  any(.spec.versions[]?; .name=="v1alpha1" and .served and
    (.schema.openAPIV3Schema.properties |
      (.spec.required // [] | index("info")!=null) and .spec.properties.install.type=="object" and
      .spec.properties.scheduling.type=="object" and .status.properties.version.type=="string" and
      .spec.properties.version==null and .spec.properties.resourceLimits==null))
