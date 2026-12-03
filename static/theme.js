(() => {
  const storageKey = 'checkin-theme';
  const systemTheme = window.matchMedia('(prefers-color-scheme: dark)');
  let selectedTheme;

  function readTheme() {
    try {
      const saved = localStorage.getItem(storageKey);
      selectedTheme = saved === 'light' || saved === 'dark' ? saved : undefined;
    } catch {
      // Keep the page's current selection when browser storage is unavailable.
    }
  }

  function renderTheme() {
    const theme = selectedTheme ?? (systemTheme.matches ? 'dark' : 'light');
    document.documentElement.dataset.theme = theme;
    for (const button of document.querySelectorAll('[data-theme-choice]')) {
      button.setAttribute('aria-pressed', String(button.dataset.themeChoice === theme));
    }
  }

  readTheme();
  renderTheme();
  systemTheme.addEventListener('change', renderTheme);
  window.addEventListener('pageshow', event => {
    if (event.persisted) {
      readTheme();
      renderTheme();
    }
  });
  window.addEventListener('storage', event => {
    if (event.key === storageKey || event.key === null) {
      readTheme();
      renderTheme();
    }
  });
  document.addEventListener('DOMContentLoaded', () => {
    for (const button of document.querySelectorAll('[data-theme-choice]')) {
      button.addEventListener('click', () => {
        selectedTheme = button.dataset.themeChoice;
        try {
          localStorage.setItem(storageKey, selectedTheme);
        } catch {
          // Apply the choice for this page even if it cannot be saved.
        }
        renderTheme();
      });
    }
    renderTheme();
    for (const picker of document.querySelectorAll('.theme-picker')) picker.hidden = false;
  });
})();
