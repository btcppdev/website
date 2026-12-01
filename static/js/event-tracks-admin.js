/* Event tracks share the wizard's access and CSRF boundary. */
window.mountEventTracks = async function ({ main, tag, csrf, readonly }) {
  const host = document.createElement("div");
  host.className = "ew-tracks";
  main.append(host);
  const message = document.createElement("p");
  message.setAttribute("role", "status");
  host.append(message);
  const endpoint = `/${encodeURIComponent(tag)}/admin/tracks`;
  let data,
    selected = null,
    dirty = false;
  const el = (tag, text, cls) => {
    const n = document.createElement(tag);
    if (text !== undefined) n.textContent = text;
    if (cls) n.className = cls;
    return n;
  };
  const report = (text, error = false) => {
    message.textContent = text;
    message.className = error ? "ew-error" : "ew-success";
  };
  async function load() {
    const r = await fetch(endpoint);
    if (!r.ok || !r.headers.get("content-type")?.includes("application/json"))
      throw Error(
        "Unable to load tracks. Sign in again if your session expired.",
      );
    data = await r.json();
  }
  async function send(body) {
    const r = await fetch(endpoint, {
      method: "POST",
      headers: { "Content-Type": "application/json", "X-CSRF-Token": csrf },
      body: JSON.stringify(body),
    });
    if (!r.headers.get("content-type")?.includes("application/json"))
      throw Error(
        "Your session expired or you do not have access to these events.",
      );
    const json = await r.json();
    if (!r.ok) throw Error(json.error || "Unable to save");
  }
  function input(parent, label, value, type = "text", options) {
    const wrap = el("label", undefined, "ew-field"),
      caption = el("span", label);
    let n = el(options ? "select" : type === "textarea" ? "textarea" : "input");
    if (!options && type !== "textarea") n.type = type;
    if (options)
      for (const [v, t] of options) {
        const o = el("option", t);
        o.value = v;
        n.append(o);
      }
    n.value = value ?? "";
    n.disabled = readonly;
    wrap.append(caption, n);
    parent.append(wrap);
    return n;
  }
  function action(label, fn, primary = false) {
    const b = el("button", label, primary ? "ew-primary" : "ew-secondary");
    b.type = "button";
    b.disabled = readonly;
    b.onclick = async () => {
      b.disabled = true;
      try {
        await fn();
      } catch (e) {
        report(e.message, true);
      } finally {
        b.disabled = readonly;
      }
    };
    return b;
  }
  function section(parent, title) {
    const s = el("section", undefined, "ew-section");
    s.append(el("h2", title));
    parent.append(s);
    return s;
  }
  function choose(id) {
    if (dirty && !window.confirm("Discard unsaved track details?")) return;
    dirty = false;
    selected = id;
    render();
  }
  async function reload(text) {
    await load();
    render();
    report(text);
  }
  function link(parent, label, href) {
    const a = el("a", label, "ew-track-link");
    a.href = href;
    parent.append(a);
  }
  function render() {
    host.replaceChildren(message);
    if (!data.tracks.length && selected === null) {
      const empty = section(host, "No tracks for this event");
      empty.append(el("p", "Tracks are optional. You can add them later.", "ew-note"));
      const actions = el("div", undefined, "ew-track-actions");
      if (!readonly)
        actions.append(action("Add a track", () => choose(""), true));
      link(actions, "Continue to people & committee →", "?step=team");
      empty.append(actions);
      return;
    }
    const top = el("div", undefined, "ew-track-picker");
    host.append(top);
    for (const t of data.tracks) {
      const b = el("button", t.name + " · " + t.status, "ew-secondary");
      b.type = "button";
      b.setAttribute("aria-pressed", String(selected === t.id));
      b.onclick = () => choose(t.id);
      top.append(b);
    }
    if (!readonly) {
      const b = el("button", "+ Add track", "ew-secondary");
      b.type = "button";
      b.onclick = () => choose("");
      top.append(b);
    }
    if (data.tracks.some((t) => t.status !== "draft"))
      link(top, "View event tracks →", `/${tag}/tracks`);
    const current = data.tracks.find((t) => t.id === selected);
    const value = current
      ? structuredClone(current)
      : {
          id: "",
          track_id: "",
          name: "",
          description: "",
          color: "#DB7900",
          status: "draft",
          sponsor_availability: "open",
          sponsorship_id: "",
          sort_order: data.tracks.length,
          revision: 0,
          members: [],
          artwork_url: "",
        };
    const editor = section(host, current ? current.name : "Add a track"),
      form = el("form");
    editor.append(form);
    form.addEventListener("input", () => (dirty = true));
    let catalog;
    if (!current)
      catalog = input(form, "Start from a shared track", "", "text", [
        ["", "Create a new track"],
        ...data.catalog
          .filter((t) => !data.tracks.some((e) => e.track_id === t.id))
          .map((t) => [t.id, t.name]),
      ]);
    const grid = el("div", undefined, "ew-grid");
    form.append(grid);
    const name = input(grid, "Name", value.name),
      description = input(grid, "Description", value.description, "textarea"),
      color = input(grid, "Accent color", value.color, "color"),
      order = input(grid, "Display order", value.sort_order, "number");
    const status = input(grid, "Visibility", value.status, "text", [
      ["draft", "Draft — only the team can see it"],
      ["published", "Published"],
      ["archived", "Archived — keep its public history"],
    ]);
    if (current && current.status !== "draft")
      link(grid, "View track →", `/${tag}/tracks/${current.slug}`);
    if (catalog)
      catalog.onchange = () => {
        const t = data.catalog.find((t) => t.id === catalog.value);
        if (t) {
          name.value = t.name;
          description.value = t.description;
          color.value = t.color;
        }
        dirty = true;
        refreshArtwork();
      };
    const artworkSection = section(form, "Artwork"),
      artworkLayout = el("div", undefined, "ew-track-artwork"),
      artworkPreview = el("div", undefined, "ew-track-artwork__preview"),
      artworkImage = el("img"),
      artworkEmpty = el("span", "No illustration"),
      artworkControls = el("div", undefined, "ew-track-artwork__controls"),
      artworkNote = el("p", "", "ew-note"),
      artworkActions = el("div", undefined, "ew-track-artwork__actions");
    let artworkURL = value.artwork_url || "", uploading = false;
    artworkNote.setAttribute("role", "status");
    artworkImage.width = artworkImage.height = 144;
    artworkPreview.append(artworkImage, artworkEmpty);
    artworkLayout.append(artworkPreview, artworkControls);
    artworkSection.append(artworkLayout);
    const artworkFile = input(artworkControls, "Upload illustration", "", "file");
    artworkFile.accept = ".svg,.png,.jpg,.jpeg,image/svg+xml,image/png,image/jpeg";
    artworkControls.append(el("p", "SVG, PNG or JPEG · up to 10 MB", "ew-note"));
    artworkControls.append(artworkActions, artworkNote);
    function refreshArtwork() {
      const defaults = data.default_artwork?.[catalog ? catalog.value : value.track_id];
      const art = (artworkURL !== "/static/img/tracks/security.svg" && defaults) || {background: "#29232e", ink: "#c8b3f5"};
      const url = artworkURL || defaults?.url;
      artworkPreview.style.background = art.background;
      artworkPreview.style.color = art.ink;
      artworkImage.hidden = !url;
      artworkEmpty.hidden = !!url;
      if (url) artworkImage.src = url;
      else artworkImage.removeAttribute("src");
      artworkImage.alt = `${name.value || "Track"} illustration preview`;
      artworkNote.textContent = artworkURL
        ? "Artwork for this event only. Save track to apply changes."
        : "Using the shared track artwork.";
    }
    artworkImage.onerror = () => {
      artworkNote.textContent = "This image could not be displayed. Try uploading it again.";
      artworkNote.className = "ew-error";
    };
    const securityArt = action("Use Security illustration", () => {
      artworkURL = "/static/img/tracks/security.svg";
      artworkFile.value = "";
      artworkNote.className = "ew-note";
      dirty = true;
      refreshArtwork();
    });
    const defaultArt = action("Use default artwork", () => {
      artworkURL = "";
      artworkFile.value = "";
      artworkNote.className = "ew-note";
      dirty = true;
      refreshArtwork();
    });
    artworkActions.append(securityArt, defaultArt);
    name.addEventListener("input", () => { artworkImage.alt = `${name.value || "Track"} illustration preview`; });
    artworkFile.onchange = async () => {
      const file = artworkFile.files?.[0];
      if (!file) return;
      if (file.size > 10 * 1024 * 1024) {
        artworkNote.textContent = "Choose an image at most 10 MB.";
        artworkNote.className = "ew-error";
        artworkFile.value = "";
        return;
      }
      uploading = true;
      dirty = true;
      artworkFile.disabled = securityArt.disabled = defaultArt.disabled = true;
      const submit = form.querySelector('button[type="submit"]');
      if (submit) submit.disabled = true;
      artworkNote.textContent = "Uploading illustration…";
      artworkNote.className = "ew-note";
      try {
        const body = new FormData();
        body.append("file", file);
        const response = await fetch(`${endpoint}/artwork`, {
          method: "POST", headers: {"X-CSRF-Token": csrf}, body,
        });
        if (!response.headers.get("content-type")?.includes("application/json"))
          throw Error("Unable to upload. Sign in again if your session expired.");
        const result = await response.json();
        if (!response.ok || !result.url) throw Error(result.error || "Unable to upload artwork.");
        // A response for a discarded form must never change another track.
        if (!form.isConnected) return;
        artworkURL = result.url;
        refreshArtwork();
      } catch (error) {
        if (!form.isConnected) return;
        artworkNote.textContent = error.message;
        artworkNote.className = "ew-error";
      } finally {
        uploading = false;
        artworkFile.value = "";
        artworkFile.disabled = securityArt.disabled = defaultArt.disabled = readonly;
        if (submit) submit.disabled = readonly;
      }
    };
    refreshArtwork();
    const partners = section(form, "Track sponsor");
    const sponsor = input(
      partners,
      "Sponsorship agreement",
      value.sponsorship_id,
      "text",
      [
        ["", "No sponsor assigned"],
        ...data.sponsors.map((s) => [
          s.id,
          `${s.name} · ${s.status || "prospect"}`,
        ]),
      ],
    );
    const availability = input(
      partners,
      "Availability",
      value.sponsor_availability,
      "text",
      [
        ["open", "Looking for a sponsor"],
        ["reserved", "Reserved / in discussion"],
        ["closed", "Not accepting sponsorships"],
      ],
    );
    partners.append(
      el(
        "p",
        "Confirmed sponsors appear with their logo. An assigned prospect is shown as reserved until the agreement is committed or paid.",
        "ew-note",
      ),
    );
    link(partners, "Manage sponsorship agreements →", `/${tag}/admin/sponsors`);
    const committee = section(form, "Steering committee"),
      memberFields = [];
    for (const m of data.team.filter((m) => m.role === "steering")) {
      const row = el("div", undefined, "ew-track-member");
      const label = el("label", undefined, "ew-check"),
        check = el("input");
      check.type = "checkbox";
      check.checked = value.members.some((x) => x.member_id === m.id);
      check.disabled = readonly;
      label.append(check, el("span", m.name || m.email));
      const leadLabel = el("label", undefined, "ew-check"),
        lead = el("input");
      lead.type = "checkbox";
      lead.checked = value.members.some((x) => x.member_id === m.id && x.lead);
      lead.disabled = readonly || !check.checked;
      check.onchange = () => {
        lead.disabled = readonly || !check.checked;
        if (!check.checked) lead.checked = false;
      };
      leadLabel.append(lead, el("span", "Track lead"));
      row.append(label, leadLabel);
      committee.append(row);
      memberFields.push({ m, check, lead });
    }
    if (!memberFields.length)
      link(committee, "Add steering committee members →", "?step=team");
    if (!readonly) {
      const save = el(
        "button",
        current ? "Save track" : "Add track",
        "ew-primary",
      );
      save.type = "submit";
      form.append(save);
      if (!current)
        form.append(action("Cancel", () => choose(data.tracks[0]?.id ?? null)));
      form.onsubmit = async (e) => {
        e.preventDefault();
        if (uploading) return;
        report("Saving track…");
        form.inert = true;
        save.disabled = true;
        try {
          await send({
            action: "save",
            track: {
              ...value,
              artwork_url: artworkURL,
              track_id: catalog ? catalog.value : value.track_id,
              name: name.value,
              description: description.value,
              color: color.value,
              sort_order: Number(order.value),
              status: status.value,
              sponsorship_id: sponsor.value,
              sponsor_availability: availability.value,
              members: memberFields
                .filter((x) => x.check.checked)
                .map((x) => ({ member_id: x.m.id, lead: x.lead.checked })),
            },
          });
          dirty = false;
          await load();
          if (!selected)
            selected = data.tracks.find((t) => t.name === name.value)?.id || "";
          render();
          report("Track saved.");
        } catch (e) {
          report(e.message, true);
        } finally {
          form.inert = false;
          save.disabled = false;
        }
      };
    }
    if (!current) return;
    for (const [kind, title] of [
      ["sessions", "Sessions"],
      ["challenges", "Hackathon challenges"],
    ]) {
      const s = section(host, title),
        filter = input(s, "Find " + title.toLowerCase(), "", "search"),
        list = el("div", undefined, "ew-track-content");
      s.append(list);
      const boxes = [];
      for (const item of data[kind]) {
        const label = el("label", undefined, "ew-track-content-row"),
          box = el("input");
        box.type = "checkbox";
        box.value = item.id;
        box.disabled = readonly;
        const text = el("span"),
          track = data.tracks.find((t) => t.id === item.track_id);
        text.append(
          el("strong", item.title),
          el("small", [item.status, track?.name || "No track"].join(" · ")),
        );
        label.append(box, text);
        list.append(label);
        boxes.push({ box, label, item });
      }
      if (!boxes.length) s.append(el("p", "Nothing added yet.", "ew-note"));
      filter.oninput = () => {
        for (const x of boxes)
          x.label.hidden = !x.item.title
            .toLowerCase()
            .includes(filter.value.toLowerCase());
      };
      if (!readonly && boxes.length) {
        const row = el("div", undefined, "ew-track-actions"),
          assign = input(row, "Assign selected items to", current.id, "text", [
            ["", "No track"],
            ...data.tracks
              .filter((t) => t.status !== "archived")
              .map((t) => [t.id, t.name]),
          ]);
        row.append(
          action("Apply to selected", async () => {
            if (dirty)
              throw Error("Save your track details before assigning content.");
            const ids = boxes
              .filter((x) => x.box.checked)
              .map((x) => x.item.id);
            if (!ids.length) throw Error("Select at least one item.");
            await send({ action: "assign", kind, track_id: assign.value, ids });
            await reload("Track assignments saved.");
          }),
        );
        s.append(row);
      }
    }
    if (!readonly) {
      const bulk = section(host, "Sponsor this track across events");
      bulk.append(
        el(
          "p",
          "Apply one existing agreement to its selected events. Newly enabled tracks stay in draft.",
          "ew-note",
        ),
      );
      const agreement = input(
        bulk,
        "Sponsorship agreement",
        current.sponsorship_id,
        "text",
        [
          ["", "Choose an agreement"],
          ...data.sponsors.map((s) => [s.id, s.name]),
        ],
      );
      const events = el("div", undefined, "ew-track-events");
      bulk.append(events);
      let choices = [];
      const draw = () => {
        events.replaceChildren();
        choices = [];
        for (const e of data.sponsors.find((s) => s.id === agreement.value)
          ?.events || []) {
          const label = el("label", undefined, "ew-check"),
            box = el("input");
          box.type = "checkbox";
          label.append(box, el("span", e.name));
          events.append(label);
          choices.push({ box, id: e.id });
        }
      };
      agreement.onchange = draw;
      draw();
      bulk.append(
        action("Assign sponsor to selected events", async () => {
          if (dirty) throw Error("Save your track details first.");
          const ids = choices.filter((x) => x.box.checked).map((x) => x.id);
          if (!agreement.value || !ids.length)
            throw Error("Choose an agreement and at least one event.");
          await send({
            action: "sponsor-events",
            track_id: current.track_id,
            sponsorship_id: agreement.value,
            conference_ids: ids,
          });
          await reload("Sponsor assigned to the selected events.");
        }),
      );
    }
  }
  window.addEventListener("beforeunload", (e) => {
    if (dirty) {
      e.preventDefault();
      e.returnValue = "";
    }
  });
  try {
    await load();
    selected = data.tracks[0]?.id ?? null;
    render();
  } catch (e) {
    report(e.message, true);
  }
};
