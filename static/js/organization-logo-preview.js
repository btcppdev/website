(function () {
  "use strict";

  document.querySelectorAll(".sponsor-logo-variant").forEach(function (variant) {
    const input = variant.querySelector('input[type="file"]');
    const preview = variant.querySelector(".sponsor-logo-variant__preview");
    if (!input || !preview) return;

    const original = preview.firstElementChild;
    preview.setAttribute("aria-live", "polite");

    function reset() {
      input.setCustomValidity("");
      preview.replaceChildren(original);
    }

    function showError(message) {
      const error = document.createElement("em");
      error.textContent = message;
      preview.replaceChildren(error);
      input.setCustomValidity(message);
    }

    input.form.addEventListener("reset", reset);
    input.addEventListener("change", function () {
      reset();
      const file = input.files[0];
      if (!file) return;
      if (!file.size) return showError("This file is empty. Choose another image.");
      if (file.size > 10 * 1024 * 1024) return showError("Choose an image of 10 MB or less.");

      // Some file pickers supply a generic MIME type for SVGs. Only adjust
      // the local preview, leaving the submitted file intact.
      const source = /\.svg$/i.test(file.name) && file.type !== "image/svg+xml"
        ? file.slice(0, file.size, "image/svg+xml")
        : file;
      const url = URL.createObjectURL(source);
      const image = new Image();
      image.alt = "Preview of " + file.name;
      image.onload = function () {
        URL.revokeObjectURL(url);
      };
      image.onerror = function () {
        URL.revokeObjectURL(url);
        if (preview.contains(image)) showError("Unable to preview this image. Choose a PNG, JPEG, GIF, WebP or SVG.");
      };
      image.src = url;
      preview.replaceChildren(image);
    });
  });
})();
