// Conditional Popover API polyfill for older browsers
if (!Object.hasOwn(HTMLElement.prototype, "popover")) {
  import("https://unpkg.com/@oddbird/popover-polyfill@latest/dist/popover.min.js").catch(() => {});
}

// Responsive navbar: switch between inline and popover based on natural row width
const header = document.getElementById("site-header");
const headerInner = header?.querySelector(".header-inner");
const siteMenu = document.getElementById("site-menu");

let lastCollapsedWidth = 0;

function updateNavLayout(force = false) {
  if (!header || !headerInner || !siteMenu) return;

  const currentWidth = header.clientWidth;
  const isWide = header.classList.contains("is-wide");
  if (!force && !isWide && currentWidth <= lastCollapsedWidth) {
    return;
  }

  const wasOpen = !isWide && siteMenu.matches(":popover-open");
  header.classList.add("is-measuring");
  header.classList.add("is-wide");
  siteMenu.removeAttribute("popover");

  const fitsInline = headerInner.scrollWidth <= headerInner.clientWidth;

  if (!fitsInline) {
    header.classList.remove("is-wide");
    siteMenu.setAttribute("popover", "auto");
    lastCollapsedWidth = currentWidth;
    if (wasOpen && typeof siteMenu.showPopover === "function") {
      try {
        siteMenu.showPopover();
      } catch {
        // ignore if unsupported
      }
    }
  } else {
    lastCollapsedWidth = 0;
  }

  requestAnimationFrame(() => {
    header.classList.remove("is-measuring");
  });
}

if (header && headerInner && siteMenu) {
  updateNavLayout(true);
  const ro = new ResizeObserver(() => updateNavLayout(false));
  ro.observe(header);
  ro.observe(siteMenu);

  // Close mobile popover when a nav link is selected
  siteMenu.addEventListener("click", (event) => {
    if (event.target.closest("a") && siteMenu.hasAttribute("popover") && typeof siteMenu.hidePopover === "function") {
      try {
        siteMenu.hidePopover();
      } catch {
        // ignore
      }
    }
  });
}

// Header scrolled surface separation
function syncHeaderScroll() {
  if (!header) return;
  header.classList.toggle("is-scrolled", window.scrollY > 12);
}
syncHeaderScroll();
window.addEventListener("scroll", syncHeaderScroll, { passive: true });

// CoS / CTO / Builders role switcher
const roleInputs = document.querySelectorAll('input[name="role-tier"]');
const rolePanels = document.querySelectorAll("[data-role-panel]");

function syncRolePanels() {
  const selected = document.querySelector('input[name="role-tier"]:checked')?.value || "cos";
  for (const panel of rolePanels) {
    panel.hidden = panel.getAttribute("data-role-panel") !== selected;
  }
}

for (const input of roleInputs) {
  input.addEventListener("change", syncRolePanels);
}
syncRolePanels();

// Copy buttons for CLI commands
for (const button of document.querySelectorAll("[data-copy-target]")) {
  button.addEventListener("click", async () => {
    const id = button.getAttribute("data-copy-target");
    const target = id ? document.getElementById(id) : null;
    if (!target) return;
    try {
      await navigator.clipboard.writeText(target.textContent || "");
      const prev = button.textContent;
      button.textContent = "Copied";
      setTimeout(() => {
        button.textContent = prev;
      }, 1500);
    } catch {
      button.textContent = "Copy failed";
    }
  });
}
