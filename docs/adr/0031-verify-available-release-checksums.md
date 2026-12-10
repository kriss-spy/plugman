# Verify available release asset checksums

Plugman verifies GitHub-provided SHA-256 digests for plugin assets, including official-directory plugins. Missing digests produce warnings by default because older legitimate releases can lack them; `install --require-checksums` and `update --require-checksums` refuse such releases. Invalid digests and checksum mismatches always fail preflight, while local hashes protect downloaded bytes through installation without claiming build provenance.
