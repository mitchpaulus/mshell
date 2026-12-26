#!/bin/sh
set -eu
cd "$(dirname "$0")"
jar=${TLA2TOOLS:-"$HOME/.local/share/tlaplus/tla2tools.jar"}
case "$jar" in
    /*) ;;
    *) echo "Set TLA2TOOLS to an absolute path" >&2; exit 1 ;;
esac
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
cp FileManager.tla FileManager.cfg "$tmp/"
cd "$tmp"
check() {
    java -XX:+UseParallelGC -Xmx900m -jar "$jar" -workers 2 -cleanup -config "$1.cfg" FileManager
}
check FileManager
fault() {
    printf 'CONSTANT Fault = "%s"\nSPECIFICATION Spec\n%s %s\n' "$1" "$2" "$3" > "$1.cfg"
    if check "$1" > "$1.log" 2>&1 || ! grep -Eq "$4" "$1.log"; then
        cat "$1.log"
        echo "Expected $1 to violate $3" >&2
        exit 1
    fi
    echo "Confirmed $1 violates $3"
}
fault earlyRelease INVARIANT Ownership 'Invariant Ownership is violated'
fault acceptOld INVARIANT Fresh 'Invariant Fresh is violated'
for test in signalsOnly:Convergence noRepair:Convergence priority:InputProgress blockingSend:Shutdown; do
    fault "${test%:*}" PROPERTY "${test#*:}" 'Temporal properties were violated|Temporal property .* was violated'
done
