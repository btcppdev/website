(() => {
  'use strict';
  document.querySelectorAll('[data-ticket-open]').forEach(button => {
    button.addEventListener('click', () => document.getElementById(button.dataset.ticketOpen)?.showModal());
  });
  document.querySelectorAll('[data-ticket-close]').forEach(button => button.addEventListener('click', () => button.closest('dialog')?.close()));
  document.querySelectorAll('.dw-ticket-dialog').forEach(dialog => {
    dialog.addEventListener('click', event => {
      if (event.target !== dialog) return;
      const rect = dialog.getBoundingClientRect();
      if (event.clientX < rect.left || event.clientX > rect.right || event.clientY < rect.top || event.clientY > rect.bottom) dialog.close();
    });
  });
  document.querySelectorAll('[data-copy]').forEach(button => {
    button.addEventListener('click', async () => {
      const status = button.closest('section')?.querySelector('[data-copy-status]');
      try { await navigator.clipboard.writeText(button.dataset.copy); if (status) status.textContent = 'Code copied.'; }
      catch { if (status) status.textContent = 'Select the code above to copy it.'; }
    });
  });
  // Keep links in existing emails and form redirects useful after the move.
  const match = location.hash.match(/^#(talks|volunteer|satellites)-(.+)$/);
  if (location.pathname === '/dashboard' && match) {
    const event = [...document.querySelectorAll('[data-event-tag]')].find(link => link.dataset.eventTag === match[2]);
    if (event) location.replace(event.href + '/' + ({volunteer:'volunteering'}[match[1]] || match[1]) + location.search);
  }
})();
