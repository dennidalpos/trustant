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

import React from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it } from "vitest";
import { HeaderActionButton } from "../web/HeaderActionButton";

describe("header action button", () => {
	it("renders an icon with an accessible label and tooltip", () => {
		const markup = renderToStaticMarkup(
			<HeaderActionButton
				icon="notebook"
				label="Open notebook"
				className="notebook-toggle"
			/>,
		);

		expect(markup).toContain('aria-label="Open notebook"');
		expect(markup).toContain('title="Open notebook"');
		expect(markup).not.toContain("data-tooltip");
		expect(markup).toContain('class="icon-action notebook-toggle"');
		expect(markup).toContain("<svg");
		expect(markup).not.toContain(">Open notebook</button>");
	});

	it("passes aria-busy through while an action is in progress", () => {
		// ChatApp marks "New session" busy until the server answers (#257).
		const markup = renderToStaticMarkup(
			<HeaderActionButton
				icon="new-session"
				label="New session"
				aria-busy={true}
				disabled
			/>,
		);

		expect(markup).toContain('aria-busy="true"');
		expect(markup).toContain("disabled");
	});
});
