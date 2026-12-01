(() => {
  for (const form of document.querySelectorAll("[data-track-editor]"))
    form.addEventListener("submit", async (event) => {
      event.preventDefault();
      const button = form.querySelector("button"),
        status = form.querySelector("[role=status]");
      button.disabled = true;
      try {
        const response = await fetch(form.dataset.endpoint, {
          method: "POST",
          headers: {
            "Content-Type": "application/json",
            "X-CSRF-Token": form.dataset.csrf,
          },
          body: JSON.stringify({
            action: "assign",
            kind: "sessions",
            track_id: form.elements.EventTrackID.value,
            ids: [form.dataset.proposal],
          }),
        });
        if (!response.headers.get("content-type")?.includes("application/json"))
          throw Error("Please sign in again.");
        const result = await response.json();
        if (!response.ok) throw Error(result.error || "Unable to save");
        status.textContent = "Track saved";
      } catch (error) {
        status.textContent = error.message;
      } finally {
        button.disabled = false;
      }
    });
  for (const host of document.querySelectorAll("[data-track-filter]")) {
    const scope = document.querySelector(host.dataset.trackFilter);
    if (!scope) continue;
    const cards = [...scope.querySelectorAll("[data-track-id]")],
      tracks = new Map();
    for (const card of cards)
      if (card.dataset.trackId)
        tracks.set(card.dataset.trackId, card.dataset.trackName);
    if (!tracks.size) {
      host.hidden = true;
      continue;
    }
    const label = document.createElement("label"),
      select = document.createElement("select");
    label.textContent =
      host.dataset.highlight === "true"
        ? "Highlight track "
        : "Filter by track ";
    select.setAttribute("aria-label", label.textContent.trim());
    const all = document.createElement("option");
    all.value = "";
    all.textContent = "All tracks";
    select.append(all);
    for (const [id, name] of [...tracks].sort((a, b) =>
      a[1].localeCompare(b[1]),
    )) {
      const o = document.createElement("option");
      o.value = id;
      o.textContent = name;
      select.append(o);
    }
    label.append(select);
    host.append(label);
    select.addEventListener("change", () => {
      for (const card of cards) {
        const excluded =
          !!select.value && card.dataset.trackId !== select.value;
        if (host.dataset.highlight === "true")
          card.classList.toggle("event-track-dimmed", excluded);
        else card.hidden = excluded;
      }
    });
  }
})();
