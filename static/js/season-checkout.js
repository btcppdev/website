(function () {
  'use strict';
  document.querySelectorAll('[data-season-open]').forEach(function (link) {
    link.addEventListener('click', function (event) {
      var dialog = document.getElementById(link.dataset.seasonOpen);
      if (!dialog || typeof dialog.showModal !== 'function') return;
      event.preventDefault();
      dialog.showModal();
    });
  });
  document.querySelectorAll('.season-picker').forEach(function (dialog) {
    dialog.querySelectorAll('[data-season-close]').forEach(function (button) {
      button.addEventListener('click', function () { dialog.close(); });
    });
    dialog.addEventListener('click', function (event) {
      if (event.target !== dialog) return;
      var rect = dialog.getBoundingClientRect();
      if (event.clientX < rect.left || event.clientX > rect.right || event.clientY < rect.top || event.clientY > rect.bottom) dialog.close();
    });
  });
  // Display only: the server calculates and validates all purchase amounts.
  document.querySelectorAll('[data-season-total]').forEach(function (radio) {
    radio.addEventListener('change', function () {
      var total = document.querySelector('[data-season-payment-total]');
      if (total && radio.checked) total.textContent = radio.dataset.seasonTotal;
    });
  });
})();
