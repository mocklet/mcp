"""Set the release version in server.json: python3 scripts/stamp-server-json.py 1.3.0

Only "version" and the OCI package tags change; "remotes" (the hosted
streamable HTTP endpoint) carries no version and is kept as is.
"""

import json
import re
import sys

version = sys.argv[1]
if not re.fullmatch(r"\d+\.\d+\.\d+", version):
    sys.exit(f"not a release version: {version!r}")

with open("server.json", encoding="utf-8") as file:
    server = json.load(file)

server["version"] = version
for package in server["packages"]:
    if package["registryType"] == "oci":
        image = package["identifier"].rsplit(":", 1)[0]
        package["identifier"] = f"{image}:{version}"

if "remotes" in server and not server["remotes"]:
    sys.exit("server.json: remotes must not be empty")

with open("server.json", "w", encoding="utf-8") as file:
    json.dump(server, file, indent=2)
    file.write("\n")
