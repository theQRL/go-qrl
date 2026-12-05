#!/usr/bin/env python3
"""Rebuild the pinned migration artifact with a Hyperion compiler (not solc)."""
import argparse
import hashlib
import json
from pathlib import Path
import subprocess


def check_storage_hashes(runtime):
    """Refuse a runtime that derives a storage slot with KECCAK256.

    The source hashes with SHA-256 explicitly, so every Keccak instruction the
    compiler emits is the slot of a mapping value. A Hyperion that follows the
    512-bit state format emits KECCAK512 (0x21) there and keeps all 64 bytes of
    the digest. An earlier one emits KECCAK256 (0x20) and masks the slot to 256
    bits, which this chain cannot use. PUSH data and the compiler's trailing
    CBOR metadata are skipped.
    """
    code = bytes.fromhex(runtime)
    metadata_size = int.from_bytes(code[-2:], "big")
    end = len(code) - metadata_size - 2
    if end < 1 or code[end - 1] != 0xFE or code[end] != 0xA1:
        raise ValueError("unrecognized compiler metadata; review the storage hash check")
    pc = 0
    keccak512 = 0
    while pc < end:
        opcode = code[pc]
        if opcode == 0x20:
            raise SystemExit("the compiler derives storage slots with KECCAK256; use a Hyperion that emits KECCAK512")
        keccak512 += opcode == 0x21
        pc += 1 + (opcode - 0x5F if 0x60 <= opcode <= 0x9F else 0)
    if pc != end:
        raise ValueError("truncated PUSH in contract runtime")
    if keccak512 == 0:
        raise SystemExit("no KECCAK512 in the contract runtime; review the storage hash check")
    return runtime


parser = argparse.ArgumentParser(description=__doc__)
parser.add_argument("--hypc", required=True, help="path to Hyperion hypc")
args = parser.parse_args()
directory = Path(__file__).resolve().parent
source = (directory / "LegacyQRLMigration.hyp").read_text()
request = {
    "language": "Hyperion",
    "sources": {"LegacyQRLMigration.hyp": {"content": source}},
    "settings": {
        "optimizer": {"enabled": True, "runs": 200},
        "qrvmVersion": "zond",
        "metadata": {"bytecodeHash": "none"},
        "outputSelection": {"*": {"*": ["abi", "storageLayout", "qrvm.deployedBytecode.object"]}},
    },
}
result = subprocess.run([args.hypc, "--standard-json"], input=json.dumps(request), text=True, capture_output=True, check=True)
output = json.loads(result.stdout)
errors = [error for error in output.get("errors", []) if error["severity"] == "error"]
if errors:
    raise SystemExit("\n".join(error["formattedMessage"] for error in errors))
contract = output["contracts"]["LegacyQRLMigration.hyp"]["LegacyQRLMigration"]
expected = ["snapshotHeight", "snapshotBlockHash", "snapshotCommitment", "targetChainId", "totalUnclaimed", "remaining", "accountKind", "usedOTS", "treeHeight", "threshold", "weight"]
actual = contract["storageLayout"]["storage"]
word = "t_uint512"
mapping = "t_mapping(t_uint512,t_uint512)"
nested = "t_mapping(t_uint512,t_mapping(t_uint512,t_uint512))"
expected_types = [word] * 5 + [mapping, mapping, nested, mapping, mapping, nested]
types = contract["storageLayout"]["types"]
if (
    len(actual) != len(expected)
    or any(
        entry["label"] != name
        or int(entry["slot"]) != slot
        or entry["offset"] != 0
        or entry["type"] != expected_types[slot]
        for slot, (name, entry) in enumerate(zip(expected, actual))
    )
    or types[word] != {"encoding": "inplace", "label": "uint512", "numberOfBytes": "64"}
    or any(
        types[name]["encoding"] != "mapping"
        or types[name]["key"] != word
        or types[name]["value"] != value
        or types[name]["numberOfBytes"] != "64"
        for name, value in [(mapping, word), (nested, mapping)]
    )
):
    raise SystemExit("contract storage layout changed; update and test the genesis builder first")
artifact = {
    "compiler": subprocess.check_output([args.hypc, "--version"], text=True).strip(),
    "source_sha256": hashlib.sha256(source.encode()).hexdigest(),
    "settings": request["settings"],
    "abi": contract["abi"],
    "runtime": check_storage_hashes(contract["qrvm"]["deployedBytecode"]["object"]),
    "storage_hash": "keccak512",
    "storageLayout": contract["storageLayout"],
}
(directory / "LegacyQRLMigration.json").write_text(json.dumps(artifact, indent=2) + "\n")
print(f"Wrote LegacyQRLMigration.json ({len(artifact['runtime']) // 2} runtime bytes)")
