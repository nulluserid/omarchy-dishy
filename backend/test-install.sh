#!/usr/bin/env bash
# Exercise install.sh without ever touching the real user service/config.
set -euo pipefail
# install.sh refuses group/world-writable ancestors, so the fake HOME must not
# inherit a permissive umask (002 on some CI runners).
umask 022
cd "$(dirname "$0")/.."
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
mkdir -p "$work/home" "$work/tools" "$work/clone"
cp install.sh "$work/clone/"
cat > "$work/tools/systemctl" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$*" >> "$HOME/systemctl-calls"
EOF
chmod +x "$work/tools/systemctl"
# install.sh closes its PATH and takes systemctl from SYSTEMCTL (its one
# documented override): the decoy stat placed first on PATH must never run.
printf '#!/usr/bin/env bash\necho stat >> "$HOME/decoy-calls"\n' > "$work/tools/stat"
chmod +x "$work/tools/stat"
export HOME="$work/home" PATH="$work/tools:$PATH" SYSTEMCTL="$work/tools/systemctl"
if bash "$work/clone/install.sh" > "$work/rejected.log" 2>&1; then
    echo "Installer accepted a non-canonical checkout" >&2
    exit 1
fi
test ! -e "$HOME/systemctl-calls"
test ! -e "$HOME/.config/systemd/user"
plugin="$HOME/.config/omarchy/plugins/io.github.nulluserid.dishy"
mkdir -p "$plugin/backend/bin" "$plugin/deploy"
cp install.sh "$plugin/"
cp deploy/starlinkd.service "$plugin/deploy/"
printf '#!/usr/bin/env bash\nexit 0\n' > "$plugin/backend/bin/starlinkd"
chmod +x "$plugin/backend/bin/starlinkd"
# A missing tool (systemctl here) is refused by name before anything changes.
missing="$work/tools/no-such-systemctl"
if SYSTEMCTL="$missing" bash "$plugin/install.sh" > "$work/no-tool.log" 2>&1; then
    echo "Installer ran with a missing tool" >&2
    exit 1
fi
grep -Fq -- "$missing" "$work/no-tool.log"
test ! -e "$HOME/systemctl-calls"
test ! -e "$HOME/.config/systemd/user"
# A unit directory (or an ancestor) writable by others is refused and named;
# nothing is written and systemctl is never called.
mkdir -p "$HOME/.config/systemd/user"
for unsafe in "$HOME/.config/systemd/user" "$HOME/.config"; do
    chmod 0777 "$unsafe"
    if bash "$plugin/install.sh" > "$work/unsafe.log" 2>&1; then
        echo "Installer accepted an unsafe directory: $unsafe" >&2
        exit 1
    fi
    grep -Fq -- "$unsafe" "$work/unsafe.log"
    test ! -e "$HOME/systemctl-calls"
    test -z "$(ls -A "$HOME/.config/systemd/user")"
    chmod go-w "$unsafe"
done
unit_dir="$HOME/.config/systemd/user"
unit_dst="$unit_dir/starlinkd.service"
# A symlink at $UNIT_DST pointing to an existing file is refused; target is untouched.
printf 'sentinel target content\n' > "$work/target.txt"
ln -s "$work/target.txt" "$unit_dst"
if bash "$plugin/install.sh" > "$work/symlink-live.log" 2>&1; then
    echo "Installer accepted a symlink at $unit_dst" >&2
    exit 1
fi
grep -Fq -- "$unit_dst" "$work/symlink-live.log"
test -L "$unit_dst"
test "$(cat "$work/target.txt")" = "sentinel target content"
test ! -e "$HOME/systemctl-calls"
test "$(ls -A "$unit_dir")" = "starlinkd.service"
rm "$unit_dst"
# A broken/dangling symlink at $UNIT_DST is refused and left untouched.
ln -s "$work/nonexistent-target" "$unit_dst"
if bash "$plugin/install.sh" > "$work/symlink-broken.log" 2>&1; then
    echo "Installer accepted a broken symlink at $unit_dst" >&2
    exit 1
fi
grep -Fq -- "$unit_dst" "$work/symlink-broken.log"
test -L "$unit_dst"
test "$(readlink "$unit_dst")" = "$work/nonexistent-target"
test ! -e "$work/nonexistent-target"
test ! -e "$HOME/systemctl-calls"
test "$(ls -A "$unit_dir")" = "starlinkd.service"
rm "$unit_dst"
# A non-regular occupant (directory) at $UNIT_DST is refused and left untouched.
mkdir "$unit_dst"
printf 'keep\n' > "$unit_dst/marker"
if bash "$plugin/install.sh" > "$work/nonregular.log" 2>&1; then
    echo "Installer accepted a directory at $unit_dst" >&2
    exit 1
fi
grep -Fq -- "$unit_dst" "$work/nonregular.log"
test -d "$unit_dst"
test "$(cat "$unit_dst/marker")" = "keep"
test ! -e "$HOME/systemctl-calls"
test "$(ls -A "$unit_dir")" = "starlinkd.service"
rm -rf "$unit_dst"
# A symlink to the canonical checkout is still the same physical directory.
ln -s "$plugin" "$work/plugin-link"
bash "$work/plugin-link/install.sh" > "$work/accepted.log" 2>&1
test -f "$unit_dst"
test ! -L "$unit_dst"
cmp "$plugin/deploy/starlinkd.service" "$unit_dst"
test "$(PATH=/usr/local/bin:/usr/bin:/bin stat -c '%a' "$unit_dst")" = "644"
test "$(ls -A "$unit_dir")" = "starlinkd.service"
test "$(wc -l < "$HOME/systemctl-calls")" -eq 4
grep -Fxq -- '--user restart starlinkd.service' "$HOME/systemctl-calls"
test ! -e "$HOME/decoy-calls"
# An existing regular unit with different content is backed up and atomically replaced.
rm -f "$HOME/systemctl-calls"
printf '[Unit]\nDescription=old starlinkd\n' > "$unit_dst"
chmod 0600 "$unit_dst"
bash "$plugin/install.sh" > "$work/upgrade.log" 2>&1
test -f "$unit_dst"
test ! -L "$unit_dst"
cmp "$plugin/deploy/starlinkd.service" "$unit_dst"
test "$(PATH=/usr/local/bin:/usr/bin:/bin stat -c '%a' "$unit_dst")" = "644"
shopt -s nullglob
backups=("$unit_dir"/starlinkd.service.bak.*)
shopt -u nullglob
test "${#backups[@]}" -eq 1
test -f "${backups[0]}"
test ! -L "${backups[0]}"
test "$(cat "${backups[0]}")" = $'[Unit]\nDescription=old starlinkd'
test "$(ls -A "$unit_dir" | wc -l)" -eq 2
if ls -A "$unit_dir" | grep -Fq 'tmp'; then
    echo "Unexpected temp residue in $unit_dir" >&2
    exit 1
fi
test "$(wc -l < "$HOME/systemctl-calls")" -eq 4
test ! -e "$HOME/decoy-calls"
echo 'Installer location/side-effect tests passed'
