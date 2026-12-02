#!/usr/bin/env python3
"""Rewrite the shipped gateway-api manifest for this testbed.

Generated from the manifest in the repository rather than kept as a copy, so a
change to RBAC or the deployment shape is picked up instead of drifting.

The arguments are what a Gateway in front of Run:ai needs and no more: Run:ai
makes HTTPRoutes for HTTPS listeners only, so neither the Inference Extension
nor the direct routes of HTTP listeners are on.
"""
import os, sys, yaml

args = [
    "--loxiURL=" + os.environ["LOXIURL"],
    "--cidrPools=" + os.environ["VIP_POOL"],
    "--gatewayAPI",
    "--v=4",
]

docs = [d for d in yaml.safe_load_all(open(sys.argv[1])) if d]
for doc in docs:
    if doc.get("kind") != "Deployment":
        continue
    container = doc["spec"]["template"]["spec"]["containers"][0]
    container["image"] = os.environ["KLB_IMAGE_REF"]
    container["imagePullPolicy"] = "IfNotPresent"
    container["args"] = args

yaml.safe_dump_all(docs, sys.stdout, default_flow_style=False, sort_keys=False)
