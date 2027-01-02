#!/usr/bin/env bash
# Signs checksums.txt and then checks the signature the way the GitHub action does before it
# installs qf. GoReleaser signs before it publishes, so a signature that the action would refuse
# (Sigstore changed its certificates, this workflow was renamed) stops the release here and not in
# every customer's pipeline.
# Usage: sign-checksums.sh <file> <signature> <certificate> <version>
set -euo pipefail

cosign sign-blob "--output-signature=$2" "--output-certificate=$3" --yes "$1"

# The same file as in https://github.com/Qualflare/qualflare-action. Change it there first.
bash "$(dirname "$0")/verify-signature.sh" "$1" "$4"
