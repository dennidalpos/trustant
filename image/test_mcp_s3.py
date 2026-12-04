# Copyright 2025-2026 Nuvolaris Inc
#
# This program is free software: you can redistribute it and/or modify
# it under the terms of the GNU Affero General Public License as published
# by the Free Software Foundation, either version 3 of the License, or
# (at your option) any later version.
#
# This program is distributed in the hope that it will be useful,
# but WITHOUT ANY WARRANTY; without even the implied warranty of
# MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
# GNU Affero General Public License for more details.
#
# You should have received a copy of the GNU Affero General Public License
# along with this program.  If not, see <https://www.gnu.org/licenses/>.

import importlib.machinery
import importlib.util
import io
import os
import select
import subprocess
import sys
import tempfile
import threading
import unittest
from pathlib import Path


def load_wrapper():
    path = Path(__file__).with_name("mcp-s3")
    loader = importlib.machinery.SourceFileLoader("trustant_mcp_s3", str(path))
    spec = importlib.util.spec_from_loader(loader.name, loader)
    module = importlib.util.module_from_spec(spec)
    loader.exec_module(module)
    return module


wrapper = load_wrapper()


class MCPWrapperTest(unittest.TestCase):
    def test_pump_forwards_short_message_without_waiting_for_eof(self):
        source_read, source_write = os.pipe()
        destination_read, destination_write = os.pipe()
        source = io.TextIOWrapper(io.BufferedReader(os.fdopen(source_read, "rb", buffering=0)))
        destination = io.TextIOWrapper(io.BufferedWriter(os.fdopen(destination_write, "wb", buffering=0)))
        thread = threading.Thread(target=wrapper.pump, args=(source, destination), daemon=True)
        thread.start()

        message = b'{"jsonrpc":"2.0","method":"initialize"}\n'
        os.write(source_write, message)
        readable, _, _ = select.select([destination_read], [], [], 1)

        self.assertEqual(readable, [destination_read])
        self.assertEqual(os.read(destination_read, len(message)), message)

        os.close(source_write)
        thread.join(timeout=1)
        source.close()
        destination.close()
        os.close(destination_read)

    def test_server_sees_the_end_of_stdin(self):
        # Stands in for mcp-s3-real: answers each line and runs until EOF.
        server = "import sys\nfor line in sys.stdin:\n    sys.stdout.write(line)\n    sys.stdout.flush()\nsys.exit(7)\n"
        with tempfile.TemporaryDirectory() as directory:
            script = os.path.join(directory, "server.py")
            Path(script).write_text(server, encoding="utf-8")
            proc = subprocess.Popen(
                [sys.executable, str(Path(__file__).with_name("mcp-s3")), script],
                env={**os.environ, "TRUSTANT_MCP_S3_REAL": sys.executable},
                stdin=subprocess.PIPE,
                stdout=subprocess.PIPE,
                stderr=subprocess.DEVNULL,
            )
            try:
                out, _ = proc.communicate(b'{"id":1}\n', timeout=20)
            finally:
                proc.kill()
                proc.wait()
        self.assertEqual(out.strip(), b'{"id":1}')
        self.assertEqual(proc.returncode, 7)

    def test_rewrite_filters_bucket_listing_and_normalizes_null(self):
        message = {
            "result": {
                "tools": [
                    {"name": "s3_list_buckets"},
                    {"name": "s3_list_objects"},
                ],
                "buckets": None,
            }
        }

        rewritten = wrapper.rewrite_message(message)

        self.assertEqual(rewritten["result"]["tools"], [{"name": "s3_list_objects"}])
        self.assertEqual(rewritten["result"]["buckets"], [])


if __name__ == "__main__":
    unittest.main()
