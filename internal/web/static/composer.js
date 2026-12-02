// Composer helpers: remove uploaded media items and refresh live preview.
(function () {
  'use strict';

  document.addEventListener('click', function (e) {
    var btn = e.target && e.target.closest ? e.target.closest('[data-remove]') : null;
    if (!btn) return;
    var sel = btn.getAttribute('data-remove');
    var target = sel ? btn.closest(sel) : btn.parentElement;
    if (target) {
      target.remove();
      document.body.dispatchEvent(new CustomEvent('mediaChanged'));
    }
  });

  document.addEventListener('htmx:afterSwap', function (e) {
    if (e.detail && e.detail.target && e.detail.target.id === 'media-list') {
      var input = document.getElementById('media-file');
      if (input) input.value = '';
      document.body.dispatchEvent(new CustomEvent('mediaChanged'));
    }
  });
})();
