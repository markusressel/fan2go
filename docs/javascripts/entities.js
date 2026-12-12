/*
 * The three parts of a configuration in their colors: fans, sensors and curves, as words ("a fan", "Sensors") and as
 * their keys in `code` (`fans:`, `curve`, `sensor`). The colors are in stylesheets/extra.css.
 *
 * Not colored: the RPM sensor of a fan and the measured RPM curve ("RPM sensor", "fan curve", "PWM curve", "measured
 * curve"), lm-sensors and its command `sensors`, and code blocks, links and headings.
 */

// in a scope of its own: the scripts of the site share the global one
(() => {
  const WORDS =
    /\b(?:(?:[Ff]an)s?|(?<!lm-|\bRPM )[Ss]ensors?|(?<!\b(?:RPM|PWM|fan|measured|saturation) )[Cc]urves?)\b/g;
  // `sensors` alone is also the command of lm-sensors, so it needs its colon
  const CODE = /^(fans:?|sensors:|curves:?|curve:?|sensor:?)$/;
  // words in the links of terms.js are colored too, other links not
  const SKIP = "pre, a:not(.f2g-term), h1, h2, h3, h4, h5, h6, code, .f2g-entity";

  function entity(word) {
    return "f2g-" + word.toLowerCase().replace(/:$/, "").replace(/s$/, "");
  }

  function colorText(node) {
    const text = node.nodeValue;
    WORDS.lastIndex = 0;
    if (!WORDS.test(text)) return;
    WORDS.lastIndex = 0; // test() moved it, and matchAll starts there
    const parts = document.createDocumentFragment();
    let last = 0;
    for (const match of text.matchAll(WORDS)) {
      parts.append(text.slice(last, match.index));
      const span = document.createElement("span");
      span.textContent = match[0];
      span.className = `f2g-entity ${entity(match[0])}`;
      parts.append(span);
      last = match.index + match[0].length;
    }
    parts.append(text.slice(last));
    node.replaceWith(parts);
  }

  function colorPage() {
    const article = document.querySelector(".md-content article");
    if (!article) return;
    for (const code of article.querySelectorAll("code")) {
      if (code.closest("pre")) continue;
      const match = CODE.exec(code.textContent.trim());
      if (match) code.classList.add("f2g-entity", entity(match[1]));
    }
    const walker = document.createTreeWalker(article, NodeFilter.SHOW_TEXT, {
      acceptNode: (node) =>
        node.parentElement.closest(SKIP) ? NodeFilter.FILTER_REJECT : NodeFilter.FILTER_ACCEPT,
    });
    const nodes = [];
    while (walker.nextNode()) nodes.push(walker.currentNode);
    nodes.forEach(colorText);
  }

  // with instant navigation the theme swaps the page in itself: `document$` tells each new one
  if (typeof document$ !== "undefined") {
    document$.subscribe(colorPage);
  } else {
    document.addEventListener("DOMContentLoaded", colorPage);
  }
})();
