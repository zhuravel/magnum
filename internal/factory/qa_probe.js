(() => {
  // The factory's page probe (magnum, internal/factory/qa_probe.js). The QA
  // walker evaluates this expression in each page it captures and saves the
  // JSON string it returns, unchanged, beside the page's PNG; the factory
  // reads the page from it, never from the walker's word. The nonce shows
  // only that the walker read this run's script, not that the file is what
  // the script returned. The file starts with the expression, so a tool that
  // runs it as `return <script>` gets its value.
  //
  // text is the text the page shows: its text nodes in order, one per line,
  // open shadow roots included. Text under PRE, CODE, KBD, SAMP, TEXTAREA,
  // editable elements and code editors (CodeMirror, Monaco, Ace) is code or
  // input the page shows on purpose, and SCRIPT, STYLE, NOSCRIPT and
  // TEMPLATE are never shown, so they are left out. So is a field's
  // highlight mirror, input shown again: a text node in a sibling of a field
  // that shows (a TEXTAREA, an INPUT of a text type, an editable element),
  // or in a sibling's subtree, whose text is part of the field's value. Text
  // that is not rendered is left out too: no client rects (display none),
  // or visibility not visible. An element with display contents has no box
  // of its own, so checkVisibility() is false on it while its content
  // shows: only an element without a box for another reason is left out
  // whole. html is the page's HTML, copied into an inert document (so no
  // image of it loads), with the contents of its scripts, styles, templates
  // and noscripts emptied. text keeps at most 200000 bytes and html 400000;
  // truncated says one was cut. A page that breaks the probe gets {nonce,
  // url, error}.
  const nonce = "__MAGNUM_NONCE__";
  try {
    const TEXT_CAP = 200000;
    const HTML_CAP = 400000;
    const SKIP = new Set(["PRE", "CODE", "KBD", "SAMP", "TEXTAREA", "SCRIPT", "STYLE", "NOSCRIPT", "TEMPLATE"]);
    const EDITORS = ".cm-editor, .monaco-editor, .ace_editor";
    const encoder = new TextEncoder();
    let truncated = false;

    // cap cuts s to at most n bytes of UTF-8.
    const cap = (s, n) => {
      const bytes = encoder.encode(s);
      if (bytes.length <= n) return s;
      truncated = true;
      return new TextDecoder().decode(bytes.subarray(0, n)).replace(/\uFFFD$/, "");
    };

    // styleOf is the computed style of a text node's parent: its element, or
    // the host of the shadow root it sits in.
    const styleOf = (node) => getComputedStyle(node.parentElement || node.parentNode.host);

    // A field's highlight mirror: an app that colors the variables of an
    // editable field draws the field's own value again in an element beside
    // it, split around MARKs that may show a variable's preview value.
    // fieldValues is, for a parent node, the values of the fields among its
    // children that show: they have a box and visibility visible (opacity
    // does not count, as a field often lies see-through under its mirror).
    // A field the user does not see is no input: text built from its value
    // is the page's own. Each value is kept white space squashed, as it is
    // and with its common character references decoded, as a mirror that
    // writes the value as HTML shows it (&nbsp; as a space). The values are
    // read without touching the page: no innerHTML, which a page's Trusted
    // Types would refuse and report.
    const TEXT_INPUTS = new Set(["text", "search", "url", "email", "tel"]);
    const REFS = new Map(Object.entries({ amp: "&", lt: "<", gt: ">", quot: '"', apos: "'", nbsp: "\u00a0",
      copy: "\u00a9", reg: "\u00ae", trade: "\u2122", hellip: "\u2026", mdash: "\u2014", ndash: "\u2013",
      lsquo: "\u2018", rsquo: "\u2019", ldquo: "\u201c", rdquo: "\u201d", laquo: "\u00ab", raquo: "\u00bb" }));
    const code = (n) => (n > 0 && n <= 0x10ffff ? String.fromCodePoint(n) : "");
    const decoded = (s) => s.replace(/&(?:#(\d+)|#x([0-9a-f]+)|([a-z]+));/gi, (ref, dec, hex, name) =>
      dec ? code(Number(dec)) : hex ? code(parseInt(hex, 16)) : (REFS.get(name) ?? ref));
    const squash = (s) => s.replace(/\s+/g, " ").trim();
    const fields = new Map();
    const fieldValues = (parent) => {
      let values = fields.get(parent);
      if (values) return values;
      values = [];
      for (const el of parent.childNodes) {
        if (el.nodeType !== Node.ELEMENT_NODE) continue;
        const tag = el.nodeName.toUpperCase();
        const field = tag === "TEXTAREA" || (tag === "INPUT" && TEXT_INPUTS.has(el.type));
        const value = field ? el.value : el.isContentEditable ? el.textContent : "";
        if (!value.trim() || !el.checkVisibility?.({ visibilityProperty: true, checkVisibilityCSS: true })) continue;
        values.push(squash(value), squash(decoded(value)));
      }
      fields.set(parent, values);
      return values;
    };
    // mirrored is whether a text node shows a field's value again: it is a
    // sibling of a field that shows, or sits in a sibling's subtree, and its
    // text is part of that field's value. Each text node counts on its own,
    // so text the mirror adds (a variable's preview value) stays in.
    const mirrored = (node) => {
      let text = null;
      for (let n = node; n.parentNode; n = n.parentNode) {
        const values = fieldValues(n.parentNode);
        if (values.length === 0) continue;
        text ??= squash(node.nodeValue);
        if (values.some((v) => v.includes(text))) return true;
      }
      return false;
    };

    const range = document.createRange();
    const filter = {
      acceptNode(node) {
        if (node.nodeType === Node.TEXT_NODE) {
          if (!node.nodeValue.trim()) return NodeFilter.FILTER_SKIP;
          range.selectNodeContents(node);
          if (range.getClientRects().length === 0 || styleOf(node).visibility !== "visible") return NodeFilter.FILTER_SKIP;
          if (mirrored(node)) return NodeFilter.FILTER_SKIP;
          return NodeFilter.FILTER_ACCEPT;
        }
        if (SKIP.has(node.nodeName.toUpperCase()) || node.isContentEditable || node.matches(EDITORS)) return NodeFilter.FILTER_REJECT;
        if (node.checkVisibility && !node.checkVisibility() && getComputedStyle(node).display !== "contents") return NodeFilter.FILTER_REJECT;
        return NodeFilter.FILTER_ACCEPT;
      },
    };

    // UTF-16 units count no more than UTF-8 bytes, so stopping on them
    // never stops short of the cap.
    const parts = [];
    let units = 0;
    const walk = (root) => {
      const walker = document.createTreeWalker(root, NodeFilter.SHOW_ELEMENT | NodeFilter.SHOW_TEXT, filter);
      for (let node = walker.nextNode(); node && units <= TEXT_CAP; node = walker.nextNode()) {
        if (node.nodeType === Node.TEXT_NODE) {
          parts.push(node.nodeValue);
          units += node.nodeValue.length + 1;
        } else if (node.shadowRoot) {
          walk(node.shadowRoot);
        }
      }
    };
    walk(document.body || document.documentElement);
    const text = cap(parts.join("\n"), TEXT_CAP);

    const copy = document.implementation.createHTMLDocument("").importNode(document.documentElement, true);
    for (const el of copy.querySelectorAll("script, style, template, noscript")) {
      el.replaceChildren();
      if (el.content) el.content.replaceChildren();
    }
    const html = cap(copy.outerHTML, HTML_CAP);

    const root = document.documentElement;
    const clipped = (el) => !!el && ["hidden", "clip"].includes(getComputedStyle(el).overflowX);
    return JSON.stringify({
      nonce,
      url: location.href,
      status: performance.getEntriesByType("navigation")[0]?.responseStatus || 0,
      title: document.title,
      overflow_x: root.scrollWidth > root.clientWidth + 1 && !clipped(root) && !clipped(document.body),
      text,
      html,
      truncated,
    });
  } catch (e) {
    return JSON.stringify({ nonce, url: String(location.href), error: String((e && e.message) || e || "probe error").slice(0, 500) });
  }
})()
