// Licensed to the Apache Software Foundation (ASF) under one
// or more contributor license agreements.  See the NOTICE file
// distributed with this work for additional information
// regarding copyright ownership.  The ASF licenses this file
// to you under the Apache License, Version 2.0 (the
// "License"); you may not use this file except in compliance
// with the License.  You may obtain a copy of the License at
//
//   http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing,
// software distributed under the License is distributed on an
// "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY
// KIND, either express or implied.  See the License for the
// specific language governing permissions and limitations
// under the License.

import { parseEndpoint, injectConnector, error, status, defineTool, endpointArg } from "../lib.ts"

// WHY: Tika is an internal truserverless service with no entry in the
// platform config, so the URL defaults to the in-cluster service name.
// TIKA_URL in the app environment overrides it.
export const TIKA_DEFAULT_URL = "http://tika:9998"

export default defineTool({
  name: "action_add_tika",
  config: {
    description:
      "Add an Apache Tika text-extraction client to an endpoint's context. Provides ctx.TIKA with extract(data, content_type=None) -> str, metadata(data, content_type=None) -> dict and version() -> str. data is the raw document bytes (PDF, Office, HTML, email, ...), for example the Body of an S3 get_object.",
    inputSchema: { endpoint: endpointArg },
  },
  handler({ endpoint }) {
    let ep
    try {
      ep = parseEndpoint(endpoint)
    } catch (e) {
      return error(`Error: ${(e as Error).message}`)
    }
    const injection = `
#--param TIKA_URL "$TIKA_URL"
import requests
class TikaClient:
  def __init__(self, url, timeout=120):
    self.url = url.rstrip("/")
    self.timeout = timeout
  def _put(self, path, data, accept, content_type):
    headers = {"Accept": accept}
    if content_type:
      headers["Content-Type"] = content_type
    r = requests.put(self.url + path, data=data, headers=headers, timeout=self.timeout)
    r.raise_for_status()
    return r
  def extract(self, data, content_type=None):
    return self._put("/tika", data, "text/plain", content_type).content.decode("utf-8", "replace")
  def metadata(self, data, content_type=None):
    return self._put("/meta", data, "application/json", content_type).json()
  def version(self):
    r = requests.get(self.url + "/version", timeout=10)
    r.raise_for_status()
    return r.text.strip()
def init_tika(args, ctx):
  url = args.get("TIKA_URL") or os.getenv("TIKA_URL") or ""
  if not url.startswith("http"):
    url = "${TIKA_DEFAULT_URL}"
  ctx.TIKA = TikaClient(url)
  ctx.TIKA_URL = url
builder.append(init_tika)`

    return status(
      injectConnector({
        endpoint: ep,
        label: "Tika",
        guard: "init_tika",
        injection,
        available:
          `  ctx.TIKA — Apache Tika client: extract(data, content_type=None) -> str, metadata(data, content_type=None) -> dict, version() -> str\n  ctx.TIKA_URL — the Tika server URL (default ${TIKA_DEFAULT_URL}, override with TIKA_URL)\n\nVerification contract:\n  Call ctx.TIKA.version() and extract() on a small known document and compare the returned text. Pass raw bytes, never a file path or a URL.`,
      }),
    )
  },
})
