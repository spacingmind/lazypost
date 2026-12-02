// Small progressive enhancements. No framework: htmx does the heavy lifting.
(function () {
  'use strict';

  // htmx requests carry the session's CSRF token.
  document.addEventListener('htmx:configRequest', function (e) {
    var meta = document.querySelector('meta[name="csrf-token"]');
    if (meta && meta.content) {
      e.detail.headers['X-CSRF-Token'] = meta.content;
    }
  });

  // <form data-confirm="Delete this post?"> asks before submitting.
  document.addEventListener('submit', function (e) {
    var msg = e.target && e.target.getAttribute && e.target.getAttribute('data-confirm');
    if (msg && !window.confirm(msg)) {
      e.preventDefault();
    }
  });

  // A failed htmx request (network error, 5xx) shows a visible message.
  document.addEventListener('htmx:responseError', function () {
    var main = document.querySelector('main');
    if (!main) return;
    var div = document.createElement('div');
    div.className = 'flash error';
    div.setAttribute('role', 'alert');
    div.textContent = 'That did not work. Please try again.';
    main.prepend(div);
  });
})();
