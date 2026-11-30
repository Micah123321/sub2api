// Blocking, same-origin bootstrap: apply the preference before CSS paints.
(() => {
  let theme = 'system';
  try { theme = localStorage.getItem('sub2api-plugin-theme') || 'system'; } catch {}
  const dark = theme === 'dark' || (theme !== 'light' && theme !== 'dark' && matchMedia('(prefers-color-scheme: dark)').matches);
  document.documentElement.classList.toggle('dark', dark);
  document.documentElement.style.colorScheme = dark ? 'dark' : 'light';
})();
