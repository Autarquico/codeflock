# shellcheck shell=sh
# shellcheck disable=SC2154
# Inventory scenarios: what the build job of release.yml records and the sign-publish job checks (inventory.sh).

inventory() { run_cmd sh "$RELEASE_DIR/inventory.sh" "$@"; }

# recorded_dist: a dist with its SHA256SUMS; the digest goes to $T/digest.
recorded_dist() {
	make_dist "$T/dist"
	inventory record "$T/dist"
	assert_rc 0
	cp "$T/out" "$T/digest"
}

TestScenario_Inventory_recordThenVerifyPasses() {
	recorded_dist
	[ "$(cat "$T/digest")" = "$(hash_of "$T/dist/SHA256SUMS")" ] || fail "record printed another digest"
	[ "$(wc -l <"$T/dist/SHA256SUMS" | tr -d ' ')" -eq 4 ] || fail "SHA256SUMS does not list four tarballs"
	inventory verify "$T/dist" "$(cat "$T/digest")"
	assert_rc 0
}

TestScenario_Inventory_recordRejectsAMissingTarball() {
	make_dist "$T/dist"
	rm "$T/dist/cflk_${BARE_VERSION}_linux_arm64.tar.gz"
	inventory record "$T/dist"
	assert_rc 1
	assert_out_contains "3 tarballs, want 4"
}

TestScenario_Inventory_verifyRejectsAnotherDigest() {
	recorded_dist
	inventory verify "$T/dist" "$(printf '0%.0s' $(seq 64))"
	assert_rc 1
	assert_out_contains "not the one the build recorded"
}

TestScenario_Inventory_verifyRejectsAnEmptyDigest() {
	recorded_dist
	inventory verify "$T/dist" ""
	assert_rc 1
}

TestScenario_Inventory_verifyRejectsAChangedTarball() {
	recorded_dist
	printf 'x' >>"$T/dist/cflk_${BARE_VERSION}_darwin_amd64.tar.gz"
	inventory verify "$T/dist" "$(cat "$T/digest")"
	assert_rc 1
	assert_out_contains "does not match SHA256SUMS"
}

TestScenario_Inventory_verifyRejectsAnExtraFile() {
	recorded_dist
	: >"$T/dist/extra"
	inventory verify "$T/dist" "$(cat "$T/digest")"
	assert_rc 1
	assert_out_contains "other files"
}

TestScenario_Inventory_verifyRejectsADirectory() {
	recorded_dist
	mkdir "$T/dist/sub"
	inventory verify "$T/dist" "$(cat "$T/digest")"
	assert_rc 1
}

TestScenario_Inventory_verifyRejectsASymlinkedTarball() {
	recorded_dist
	name="cflk_${BARE_VERSION}_linux_amd64.tar.gz"
	mv "$T/dist/$name" "$T/$name"
	ln -s "$T/$name" "$T/dist/$name"
	inventory verify "$T/dist" "$(cat "$T/digest")"
	assert_rc 1
	assert_out_contains "is a symlink"
}

TestScenario_Inventory_badUsageExits2() {
	inventory list "$T"
	assert_rc 2
}
