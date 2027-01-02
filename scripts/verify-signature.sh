#!/usr/bin/env bash
# Checks that a release's checksums.txt was signed by the release workflow of qualflare-cli, for
# exactly this version. Someone who can only replace files on a release can't make that signature.
# Usage: verify-signature.sh <checksums.txt> <version>
# The signature (.sig) and its certificate (.pem) must be beside the file.
#
# The release signs without a stored key: Sigstore gives it a certificate that is valid for ten
# minutes and names the workflow and the tag. So the certificate is checked for the moment it was
# made, and the name in it is compared with the one below. openssl does all of it; the runners of
# GitHub have it, and nothing more is downloaded.
set -euo pipefail

CHECKSUMS="$1"
SIGNER="URI:https://github.com/Qualflare/qualflare-cli/.github/workflows/release.yml@refs/tags/v$2"

refuse() {
  echo "::error::The signature of the qf $2 release could not be confirmed ($1). qf was not installed. Re-run the job; if it fails again, report it at https://github.com/Qualflare/qualflare-action/issues"
  exit 1
}

if ! command -v openssl > /dev/null; then
  echo "::warning title=Qualflare::openssl was not found on this runner, so only the checksum of qf is checked and not who signed it."
  exit 0
fi

DIR="$(mktemp -d)"
trap 'rm -rf "$DIR"' EXIT

# Sigstore's own certificates, from https://github.com/sigstore/root-signing (valid until 2031-10-05).
cat > "$DIR/root.pem" <<'PEM'
-----BEGIN CERTIFICATE-----
MIIB9zCCAXygAwIBAgIUALZNAPFdxHPwjeDloDwyYChAO/4wCgYIKoZIzj0EAwMw
KjEVMBMGA1UEChMMc2lnc3RvcmUuZGV2MREwDwYDVQQDEwhzaWdzdG9yZTAeFw0y
MTEwMDcxMzU2NTlaFw0zMTEwMDUxMzU2NThaMCoxFTATBgNVBAoTDHNpZ3N0b3Jl
LmRldjERMA8GA1UEAxMIc2lnc3RvcmUwdjAQBgcqhkjOPQIBBgUrgQQAIgNiAAT7
XeFT4rb3PQGwS4IajtLk3/OlnpgangaBclYpsYBr5i+4ynB07ceb3LP0OIOZdxex
X69c5iVuyJRQ+Hz05yi+UF3uBWAlHpiS5sh0+H2GHE7SXrk1EC5m1Tr19L9gg92j
YzBhMA4GA1UdDwEB/wQEAwIBBjAPBgNVHRMBAf8EBTADAQH/MB0GA1UdDgQWBBRY
wB5fkUWlZql6zJChkyLQKsXF+jAfBgNVHSMEGDAWgBRYwB5fkUWlZql6zJChkyLQ
KsXF+jAKBggqhkjOPQQDAwNpADBmAjEAj1nHeXZp+13NWBNa+EDsDP8G1WWg1tCM
WP/WHPqpaVo0jhsweNFZgSs0eE7wYI4qAjEA2WB9ot98sIkoF3vZYdd3/VtWB5b9
TNMea7Ix/stJ5TfcLLeABLE4BNJOsQ4vnBHJ
-----END CERTIFICATE-----
PEM
cat > "$DIR/intermediate.pem" <<'PEM'
-----BEGIN CERTIFICATE-----
MIICGjCCAaGgAwIBAgIUALnViVfnU0brJasmRkHrn/UnfaQwCgYIKoZIzj0EAwMw
KjEVMBMGA1UEChMMc2lnc3RvcmUuZGV2MREwDwYDVQQDEwhzaWdzdG9yZTAeFw0y
MjA0MTMyMDA2MTVaFw0zMTEwMDUxMzU2NThaMDcxFTATBgNVBAoTDHNpZ3N0b3Jl
LmRldjEeMBwGA1UEAxMVc2lnc3RvcmUtaW50ZXJtZWRpYXRlMHYwEAYHKoZIzj0C
AQYFK4EEACIDYgAE8RVS/ysH+NOvuDZyPIZtilgUF9NlarYpAd9HP1vBBH1U5CV7
7LSS7s0ZiH4nE7Hv7ptS6LvvR/STk798LVgMzLlJ4HeIfF3tHSaexLcYpSASr1kS
0N/RgBJz/9jWCiXno3sweTAOBgNVHQ8BAf8EBAMCAQYwEwYDVR0lBAwwCgYIKwYB
BQUHAwMwEgYDVR0TAQH/BAgwBgEB/wIBADAdBgNVHQ4EFgQU39Ppz1YkEZb5qNjp
KFWixi4YZD8wHwYDVR0jBBgwFoAUWMAeX5FFpWapesyQoZMi0CrFxfowCgYIKoZI
zj0EAwMDZwAwZAIwPCsQK4DYiZYDPIaDi5HFKnfxXx6ASSVmERfsynYBiX2X6SJR
nZU84/9DZdnFvvxmAjBOt6QpBlc4J/0DxvkTCqpclvziL6BCCPnjdlIB3Pu3BxsP
mygUY7Ii2zbdCdliiow=
-----END CERTIFICATE-----
PEM

{
  openssl base64 -d -A -in "$CHECKSUMS.sig" -out "$DIR/signature" &&
    openssl base64 -d -A -in "$CHECKSUMS.pem" -out "$DIR/certificate.pem" &&
    openssl x509 -in "$DIR/certificate.pem" -noout -pubkey > "$DIR/key.pem"
} 2> /dev/null || refuse "its signature files can't be read" "$2"

openssl dgst -sha256 -verify "$DIR/key.pem" -signature "$DIR/signature" "$CHECKSUMS" > /dev/null 2>&1 ||
  refuse "checksums.txt is not the file that was signed" "$2"

# GNU date, then the one of macOS.
MADE="$(openssl x509 -in "$DIR/certificate.pem" -noout -startdate)"
MADE="${MADE#notBefore=}"
AT="$(date -u -d "$MADE" +%s 2> /dev/null || LC_ALL=C date -u -j -f '%b %e %T %Y %Z' "$MADE" +%s)" ||
  refuse "the date of its certificate can't be read" "$2"
openssl verify -attime "$AT" -CAfile "$DIR/root.pem" -untrusted "$DIR/intermediate.pem" "$DIR/certificate.pem" > /dev/null 2>&1 ||
  refuse "the certificate is not from Sigstore" "$2"

# A certificate has one such line. A second one could only come from text that someone put into
# another field, so then nothing is believed.
NAMES="$(openssl x509 -in "$DIR/certificate.pem" -noout -text | tr -d '\r' | grep -A1 'Subject Alternative Name' | sed 's/^ *//')"
[ "$NAMES" = "X509v3 Subject Alternative Name: critical"$'\n'"$SIGNER" ] ||
  refuse "it was not signed by the release workflow for this version" "$2"

echo "Signature OK: checksums.txt of qf $2"
