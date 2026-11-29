#!/usr/bin/env bash
# Regenerates the Authenticode test fixtures. Needs openssl, python3, java and
# a jsign jar:  JSIGN_JAR=/path/jsign-7.6.jar ./gen.sh
# Fixtures are test-only: throwaway CA, signer and TSA certificates.
set -euo pipefail
cd "$(dirname "$0")"
w=$(mktemp -d); trap 'kill $tsa_pid 2>/dev/null; rm -rf "$w"' EXIT

openssl req -x509 -newkey rsa:2048 -nodes -days 3650 -keyout "$w/root.key" -out "$w/root.pem" \
  -subj "/C=NL/O=rmmagic test/CN=rmmagic Test Code Signing Root" \
  -addext "basicConstraints=critical,CA:true" -addext "keyUsage=critical,keyCertSign,cRLSign" 2>/dev/null
sign_leaf() { # name subject extensions [issuer]
  local ca="${4:-root}"
  openssl req -newkey rsa:2048 -nodes -keyout "$w/$1.key" -out "$w/$1.csr" -subj "$2" 2>/dev/null
  printf '%b' "$3" > "$w/$1.ext"
  openssl x509 -req -in "$w/$1.csr" -CA "$w/$ca.pem" -CAkey "$w/$ca.key" -CAcreateserial \
    -days 3650 -out "$w/$1.pem" -extfile "$w/$1.ext" 2>/dev/null
}
# root -> intermediate -> signer, like GlobalSign Root R45 -> GCC R45 CodeSigning CA 2020 -> leaf.
sign_leaf inter "/C=NL/O=rmmagic test/CN=rmmagic Test CodeSigning CA" \
  "basicConstraints=critical,CA:true,pathlen:0\nkeyUsage=critical,keyCertSign,cRLSign\n"
sign_leaf signer "/C=NL/ST=Utrecht/L=Nieuwegein/O=Example Signer B.V./CN=Example Signer B.V./emailAddress=test@example.invalid" \
  "basicConstraints=CA:false\nkeyUsage=critical,digitalSignature\nextendedKeyUsage=codeSigning\n" inter
sign_leaf tsa "/C=NL/O=rmmagic test/CN=rmmagic Test TSA" \
  "basicConstraints=CA:false\nkeyUsage=critical,digitalSignature\nextendedKeyUsage=critical,timeStamping\n"
cat > "$w/ts.cnf" <<CNF
[ tsa ]
default_tsa = tsa_config
[ tsa_config ]
serial = $w/tsaserial
default_policy = 1.2.3.4.1
signer_digest = sha256
digests = sha256, sha384, sha512
accuracy = secs:1
ess_cert_id_alg = sha256
CNF
echo 01 > "$w/tsaserial"
openssl pkcs12 -export -inkey "$w/signer.key" -in "$w/signer.pem" -certfile <(cat "$w/inter.pem" "$w/root.pem") \
  -name signer -out "$w/signer.p12" -passout pass:test 2>/dev/null
cat "$w/signer.pem" "$w/inter.pem" "$w/root.pem" > "$w/chain.pem"

python3 tsa_server.py "$w" 18765 & tsa_pid=$!
sleep 1

python3 mkpe.py unsigned.exe
cp unsigned.exe signed.exe
cp unsigned.exe signed-notimestamp.exe
sign() { TESTPASS=test java -jar "$JSIGN_JAR" --keystore "$w/signer.p12" --storetype PKCS12 \
  --alias signer --storepass env:TESTPASS --certfile "$w/chain.pem" --alg SHA-256 \
  --name "rmmagic agent" --replace "$@"; }
sign --tsaurl http://127.0.0.1:18765 --tsmode RFC3161 signed.exe
sign signed-notimestamp.exe

# Expected values for the Go test.
{
  echo "signer_thumbprint=$(openssl x509 -in "$w/signer.pem" -noout -fingerprint -sha1 | cut -d= -f2 | tr -d :)"
  echo "inter_thumbprint=$(openssl x509 -in "$w/inter.pem" -noout -fingerprint -sha1 | cut -d= -f2 | tr -d :)"
  echo "root_thumbprint=$(openssl x509 -in "$w/root.pem" -noout -fingerprint -sha1 | cut -d= -f2 | tr -d :)"
  echo "signer_not_after=$(openssl x509 -in "$w/signer.pem" -noout -enddate | cut -d= -f2)"
} > expected.txt
cat expected.txt
# Sanity: the signatures verify against the test root.
for f in signed.exe signed-notimestamp.exe; do
  osslsigncode verify -CAfile "$w/root.pem" -TSA-CAfile "$w/root.pem" -in "$f" | grep -q '^Succeeded' \
    || { echo "verification of $f failed" >&2; exit 1; }
done
echo "fixtures verified"
