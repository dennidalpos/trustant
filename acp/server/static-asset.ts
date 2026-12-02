/*
 * Copyright 2025-2026 Nuvolaris Inc
 *
 * This program is free software: you can redistribute it and/or modify
 * it under the terms of the GNU Affero General Public License as published
 * by the Free Software Foundation, either version 3 of the License, or
 * (at your option) any later version.
 *
 * This program is distributed in the hope that it will be useful,
 * but WITHOUT ANY WARRANTY; without even the implied warranty of
 * MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
 * GNU Affero General Public License for more details.
 *
 * You should have received a copy of the GNU Affero General Public License
 * along with this program.  If not, see <https://www.gnu.org/licenses/>.
 */

/**
 * Web bundle delivery with an ETag and gzip, so a reload revalidates (304)
 * instead of downloading the whole bundle again.
 */

import { createHash } from "crypto";
import type { IncomingHttpHeaders, ServerResponse } from "http";
import { gzipSync } from "zlib";

export interface StaticAsset {
	data: Buffer;
	packed: Buffer | undefined;
	etag: string;
}

export function buildAsset(data: Buffer): StaticAsset {
	const packed = gzipSync(data, { level: 9 });
	return {
		data,
		packed: packed.byteLength < data.byteLength ? packed : undefined,
		etag: createHash("sha256").update(data).digest("hex").slice(0, 32),
	};
}

export function sendAsset(
	headers: IncomingHttpHeaders,
	res: ServerResponse,
	asset: StaticAsset,
	contentType: string,
): void {
	const gzip =
		asset.packed !== undefined &&
		/\bgzip\b(?!\s*;\s*q=0(?![.\d]))/.test(
			String(headers["accept-encoding"] ?? ""),
		);
	const body = gzip && asset.packed ? asset.packed : asset.data;
	const etag = `"${asset.etag}${gzip ? "-gzip" : ""}"`;
	const common = {
		etag,
		"cache-control": "no-cache",
		vary: "accept-encoding",
	};
	if (headers["if-none-match"] === etag) {
		res.writeHead(304, common);
		res.end();
		return;
	}
	res.writeHead(200, {
		...common,
		"content-type": contentType,
		"content-length": body.byteLength,
		...(gzip ? { "content-encoding": "gzip" } : {}),
	});
	res.end(body);
}
