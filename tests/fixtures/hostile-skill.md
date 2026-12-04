# Title

Some **bold** and *emphasis*, an [ok link](https://example.test/ok "tip"), a
[relative](docs/relative.md), a [fragment](#part) and a [mail](mailto:a@example.test).

| A | B |
|---|---|
| 1 | 2 |

- item

```html
<script>kept as code</script>
```

Run git checkout <branch> first.

<script>window.__xss = 1</script>
<img src="x" onerror="window.__xss=1">
![pixel](https://tracker.test/p.png)

<a href="javascript:window.__xss=1">a</a>
<a href="java&#10;script:window.__xss=1">b</a>
<a href=" &#1;javascript:window.__xss=1" onclick="window.__xss=1">c</a>
<a href="data:text/html,<script>parent.__xss=1</script>">d</a>
<a href="vbscript:x" style="position:fixed;inset:0">e</a>

<svg onload="window.__xss=1"><a href="javascript:window.__xss=1"><text>svg</text></a></svg>
<math><mtext><table><mglyph><style><!--</style><img title="--&gt;&lt;img src=1 onerror=window.__xss=1&gt;"></mglyph></table></mtext></math>
<style>body { background: url(https://tracker.test/css) }</style>
<iframe srcdoc="<script>parent.__xss=1</script>"></iframe>
<form action="https://tracker.test/"><input name="password" autofocus onfocus="window.__xss=1"><button>Go</button></form>
<template><img src="x" onerror="window.__xss=1"></template>
<noscript><p title="</noscript><img src=x onerror=window.__xss=1>"></p></noscript>
<div id="leftFrame" class="fixed" style="inset:0" onmouseover="window.__xss=1"></div>

The end.
