#!/bin/bash
# Throwaway certificates for T20 step 7. Sourced by vpn-gateway.sh, not executed.
# EC P-256 keys, written mode 600; nothing here prints a key.

# pki_ca <dir>: a CA in <dir>/ca.crt and <dir>/ca.key.
pki_ca() {
  local d=$1
  mkdir -p "$d" && chmod 700 "$d" || return 1
  ( umask 077; openssl ecparam -name prime256v1 -genkey -noout -out "$d/ca.key" ) || return 1
  printf '[req]\ndistinguished_name=dn\nx509_extensions=ext\nprompt=no\n[dn]\nCN=nrt-e2e-vpngw-ca\n[ext]\nbasicConstraints=critical,CA:TRUE\nkeyUsage=critical,keyCertSign,cRLSign\nsubjectKeyIdentifier=hash\n' > "$d/ca.cnf"
  openssl req -new -x509 -sha256 -days 2 -key "$d/ca.key" -config "$d/ca.cnf" -out "$d/ca.crt" 2>/dev/null
}

# pki_leaf <dir> <name>: a certificate with subject CN=<name> signed by the CA in <dir>,
# in <dir>/<name>.crt and <dir>/<name>.key. Call it again for a new key and certificate.
pki_leaf() {
  local d=$1 n=$2
  ( umask 077; openssl ecparam -name prime256v1 -genkey -noout -out "$d/$n.key" ) || return 1
  printf 'basicConstraints=CA:FALSE\nkeyUsage=digitalSignature\nextendedKeyUsage=serverAuth,clientAuth\nsubjectAltName=DNS:%s\n' "$n" > "$d/$n.ext"
  openssl req -new -key "$d/$n.key" -subj "/CN=$n" -out "$d/$n.csr" 2>/dev/null &&
    openssl x509 -req -sha256 -days 2 -in "$d/$n.csr" -CA "$d/ca.crt" -CAkey "$d/ca.key" -CAcreateserial -extfile "$d/$n.ext" -out "$d/$n.crt" 2>/dev/null
}

# pki_dn <name>: the identity of that leaf in strongSwan form (and as peerID).
pki_dn() { echo "CN=$1"; }
