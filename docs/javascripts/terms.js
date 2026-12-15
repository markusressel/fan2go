/*
 * Links like Wikipedia's: the first mention of a term on a page links to the place that explains it. A term is a word
 * or phrase of the text ("fan analysis", case-insensitive) or a config key or command in `code` (`minPwm`, exact). Not
 * linked: mentions on the page the term points to, in headings, code blocks and existing links.
 *
 * Targets are paths of the site (as in the address bar after /fan2go/<version>/), with an anchor. `make docs` checks
 * that each one exists (scripts/check-terms.py), so keep the TERMS block valid JSON.
 */

// in a scope of its own: the scripts of the site share the global one
(() => {
  // TERMS-BEGIN
  const TERMS = {
    "text": {
      "fan analysis": "how-it-works/#initialization",
      "analysis of a fan": "how-it-works/#initialization",
      "RPM curve": "how-it-works/#initialization",
      "kick start": "how-it-works/#kick-start-from-standstill",
      "stalls": "how-it-works/#stalled-fans",
      "sensor failure": "how-it-works/#sensor-failures",
      "stale": "how-it-works/#sensor-failures",
      "control algorithm": "how-it-works/#fan-controllers",
      "control cycle": "how-it-works/#cycle",
      "hardware quirks": "reference/hardware-quirks/",
      "libsensors": "how-it-works/#device-detection",
      "lm-sensors": "getting-started/install/",
      "curve value": "configuration/curves/#speed-values",
      "curve values": "configuration/curves/#speed-values",
      "target value": "configuration/fans/#pwm-mapping",
      "target values": "configuration/fans/#pwm-mapping",
      "raw value": "configuration/fans/#pwm-mapping",
      "raw values": "configuration/fans/#pwm-mapping",
      "duration": "configuration/#durations",
      "durations": "configuration/#durations",
      "systemd unit": "guides/service/#systemd",
      "drop-in": "guides/service/#systemd",
      "reload": "guides/service/#reloading-the-configuration",
      "exit code": "reference/cli/#exit-codes",
      "event stream": "reference/api/#event-stream",
      "REST API": "reference/api/#rest-endpoints",
      "Prometheus": "reference/metrics/",
      "external commands": "guides/external-commands/",
      "glossary": "development/interfaces/#glossary"
    },
    "code": {
      "fans": "configuration/fans/",
      "fans:": "configuration/fans/",
      "sensors:": "configuration/sensors/",
      "curves": "configuration/curves/",
      "curves:": "configuration/curves/",
      "hwmon": "how-it-works/#device-detection",
      "nvidia": "configuration/fans/#nvidia",
      "disk": "configuration/sensors/#disk",
      "linear": "configuration/curves/#linear",
      "staircase": "configuration/curves/#staircase",
      "function": "configuration/curves/#function",
      "platform": "configuration/fans/#platform-names",
      "rpmSensor": "configuration/fans/#broken-rpm-signal",
      "rpmSensor: false": "configuration/fans/#broken-rpm-signal",
      "neverStop": "how-it-works/#fans-that-must-never-stop",
      "neverStop: true": "how-it-works/#fans-that-must-never-stop",
      "minPwm": "configuration/fans/#speed-range",
      "startPwm": "configuration/fans/#speed-range",
      "maxPwm": "how-it-works/#maxpwm",
      "maxPwmRule": "how-it-works/#maxpwm",
      "maxPwmRule: saturation": "how-it-works/#maxpwm",
      "pwmMap": "configuration/fans/#pwm-mapping",
      "setPwmToGetPwmMap": "configuration/fans/#pwm-mapping",
      "kickStart": "how-it-works/#kick-start-from-standstill",
      "kickStart.mode": "how-it-works/#kick-start-from-standstill",
      "onSensorFailure": "configuration/fans/#sensor-failure",
      "controlMode": "configuration/fans/#on-exit",
      "controlMode.onExit": "configuration/fans/#on-exit",
      "useUnscaledCurveValues": "configuration/fans/#unscaled-curve-values",
      "useUnscaledCurveValues: true": "configuration/fans/#unscaled-curve-values",
      "controlAlgorithm": "configuration/fans/#smoothing",
      "sanityCheck": "configuration/fans/#sanity-checks",
      "simulatedMaxRpm": "configuration/fans/#simulated-rpm",
      "dbPath": "configuration/#global-options",
      "tempSensorPollingRate": "how-it-works/#monitoring",
      "rpmPollingRate": "how-it-works/#monitoring",
      "tempRollingWindowSize": "how-it-works/#monitoring",
      "rpmRollingWindowSize": "how-it-works/#monitoring",
      "sensorStaleTimeout": "how-it-works/#sensor-failures",
      "fanResponseDelay": "how-it-works/#slow-drivers-and-fans",
      "pwmSetDelay": "how-it-works/#slow-drivers-and-fans",
      "runFanInitializationInParallel": "guides/faq/#my-components-are-overheating-during-initialization-what-can-i-do-about-this",
      "fanController.adjustmentTickRate": "how-it-works/#cycle",
      "adjustmentTickRate": "how-it-works/#cycle",
      "statistics": "reference/metrics/",
      "api": "reference/api/",
      "fan2go detect": "getting-started/first-steps/#find-your-fans-and-sensors",
      "fan2go config validate": "configuration/#verify-your-configuration",
      "config validate": "configuration/#verify-your-configuration",
      "fan init": "how-it-works/#re-running-the-analysis",
      "fan2go fan --id <id> init": "how-it-works/#re-running-the-analysis",
      "fan2go fan --id <id> curve": "reference/cli/#print-fan-curve-data",
      "SIGHUP": "guides/service/#reloading-the-configuration"
    }
  };
  // TERMS-END

  const SKIP = "pre, a, h1, h2, h3, h4, h5, h6, .headerlink";

  function escape(text) {
    return text.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
  }

  // the root of this version of the site, from the theme's link to the home page (/fan2go/dev/, or / in a preview)
  function siteRoot() {
    const home = document.querySelector("a.md-logo");
    return home ? new URL(home.getAttribute("href"), location.href) : new URL("/", location.href);
  }

  function link(root, target, child) {
    const a = document.createElement("a");
    a.href = new URL(target, root).href;
    a.className = "f2g-term";
    a.append(child);
    return a;
  }

  function linkPage() {
    const article = document.querySelector(".md-content article");
    if (!article) return;
    const root = siteRoot();
    const page = (path) => path.replace(/index\.html$/, "");
    const here = page(location.pathname);
    const onThisPage = (target) => page(new URL(target, root).pathname) === here;

    // config keys and commands in code, by their exact text
    const linkedCode = new Set();
    for (const code of article.querySelectorAll("code")) {
      if (code.closest(SKIP)) continue;
      const key = code.textContent.trim();
      const target = TERMS.code[key];
      if (!target || linkedCode.has(key) || onThisPage(target)) continue;
      linkedCode.add(key);
      code.replaceWith(link(root, target, code.cloneNode(true)));
    }

    // words and phrases of the text, longest first, case-insensitive, whole words
    const lookup = Object.fromEntries(Object.entries(TERMS.text).map(([k, v]) => [k.toLowerCase(), v]));
    const phrases = Object.keys(lookup).sort((a, b) => b.length - a.length);
    const pattern = new RegExp(`\\b(${phrases.map(escape).join("|")})\\b`, "i");
    const linked = new Set();
    const walker = document.createTreeWalker(article, NodeFilter.SHOW_TEXT, {
      acceptNode: (node) =>
        node.parentElement.closest(SKIP + ", code") ? NodeFilter.FILTER_REJECT : NodeFilter.FILTER_ACCEPT,
    });
    const nodes = [];
    while (walker.nextNode()) nodes.push(walker.currentNode);
    for (let node of nodes) {
      let match;
      while (node && (match = pattern.exec(node.nodeValue))) {
        const phrase = match[1].toLowerCase();
        const target = lookup[phrase];
        const end = match.index + match[1].length;
        if (linked.has(phrase) || onThisPage(target)) {
          // look on behind this mention
          node = end < node.nodeValue.length ? node.splitText(end) : null;
          continue;
        }
        linked.add(phrase);
        const word = node.splitText(match.index);
        const rest = word.length > match[1].length ? word.splitText(match[1].length) : null;
        word.replaceWith(link(root, target, word.cloneNode()));
        node = rest;
      }
    }
  }

  // before entities.js (see zensical.toml), which then colors the words inside these links
  if (typeof document$ !== "undefined") {
    document$.subscribe(linkPage);
  } else {
    document.addEventListener("DOMContentLoaded", linkPage);
  }
})();
