(function () {
  "use strict";

  const signinView = document.getElementById("signin-view");
  const chatView = document.getElementById("chat-view");
  const tabSignin = document.getElementById("tab-signin");
  const tabRegister = document.getElementById("tab-register");
  const signinForm = document.getElementById("signin-form");
  const emailInput = document.getElementById("email-input");
  const signinSubmit = document.getElementById("signin-submit");
  const signinFeedback = document.getElementById("signin-feedback");
  const registerForm = document.getElementById("register-form");
  const registerHouseholdInput = document.getElementById("register-household-name");
  const registerMemberInput = document.getElementById("register-member-name");
  const registerEmailInput = document.getElementById("register-email");
  const registerTimezoneInput = document.getElementById("register-timezone");
  const registerTimezoneList = document.getElementById("register-timezone-list");
  const registerSubmit = document.getElementById("register-submit");
  const registerFeedback = document.getElementById("register-feedback");
  const messageList = document.getElementById("message-list");
  const emptyState = document.getElementById("empty-state");
  const chatFeedback = document.getElementById("chat-feedback");
  const chatForm = document.getElementById("chat-form");
  const chatInput = document.getElementById("chat-input");
  const chatSubmit = document.getElementById("chat-submit");
  const membersBtn = document.getElementById("members-btn");
  const membersPanel = document.getElementById("members-panel");
  const membersList = document.getElementById("members-list");
  const inviteForm = document.getElementById("invite-form");
  const inviteNameInput = document.getElementById("invite-name");
  const inviteEmailInput = document.getElementById("invite-email");
  const inviteSubmit = document.getElementById("invite-submit");
  const inviteFeedback = document.getElementById("invite-feedback");
  const recipesBtn = document.getElementById("recipes-btn");
  const recipesPanel = document.getElementById("recipes-panel");
  const recipesList = document.getElementById("recipes-list");
  const recipeImportForm = document.getElementById("recipe-import-form");
  const recipeImportUrlInput = document.getElementById("recipe-import-url");
  const recipeImportSubmit = document.getElementById("recipe-import-submit");
  const recipeImportFeedback = document.getElementById("recipe-import-feedback");
  const recipeForm = document.getElementById("recipe-form");
  const recipeTitleInput = document.getElementById("recipe-title");
  const recipePortionsInput = document.getElementById("recipe-portions");
  const recipeDescriptionInput = document.getElementById("recipe-description");
  const recipeIngredientsInput = document.getElementById("recipe-ingredients");
  const recipeInstructionsInput = document.getElementById("recipe-instructions");
  const recipeSatisfiesInput = document.getElementById("recipe-satisfies");
  const recipeConflictsInput = document.getElementById("recipe-conflicts");
  const recipeSubmit = document.getElementById("recipe-submit");
  const recipeFeedback = document.getElementById("recipe-feedback");
  const preferencesBtn = document.getElementById("preferences-btn");
  const preferencesPanel = document.getElementById("preferences-panel");
  const preferencesList = document.getElementById("preferences-list");
  const preferenceForm = document.getElementById("preference-form");
  const prefMemberSelect = document.getElementById("pref-member");
  const prefKindSelect = document.getElementById("pref-kind");
  const prefCategorySelect = document.getElementById("pref-category");
  const prefStrengthField = document.getElementById("pref-strength-field");
  const prefStrengthSelect = document.getElementById("pref-strength");
  const prefValueInput = document.getElementById("pref-value");
  const prefSubmit = document.getElementById("pref-submit");
  const prefFeedback = document.getElementById("pref-feedback");
  const staplesList = document.getElementById("staples-list");
  const stapleForm = document.getElementById("staple-form");
  const stapleNameInput = document.getElementById("staple-name");
  const stapleSubmit = document.getElementById("staple-submit");
  const stapleFeedback = document.getElementById("staple-feedback");
  const providerBtn = document.getElementById("provider-btn");
  const providerPanel = document.getElementById("provider-panel");
  const providerStatus = document.getElementById("provider-status");
  const providerForm = document.getElementById("provider-form");
  const providerSelect = document.getElementById("provider-select");
  const providerBaseUrlInput = document.getElementById("provider-base-url");
  const providerModelInput = document.getElementById("provider-model");
  const providerApiKeyRefInput = document.getElementById("provider-api-key-ref");
  const providerTimeoutInput = document.getElementById("provider-timeout");
  const providerSubmit = document.getElementById("provider-submit");
  const providerTest = document.getElementById("provider-test");
  const providerReset = document.getElementById("provider-reset");
  const providerFeedback = document.getElementById("provider-feedback");
  const logoutBtn = document.getElementById("logout-btn");

  const defaultPresetBaseURLs = {
    openai: "https://api.openai.com/v1",
    openrouter: "https://openrouter.ai/api/v1",
    anthropic: "https://api.anthropic.com/v1",
    custom: "",
  };
  let presetBaseURLs = { ...defaultPresetBaseURLs };

  const fallbackTimezones = [
    "UTC",
    "America/New_York",
    "America/Chicago",
    "America/Denver",
    "America/Los_Angeles",
    "Europe/London",
    "Europe/Paris",
    "Europe/Berlin",
    "Asia/Tokyo",
    "Asia/Singapore",
    "Australia/Sydney",
    "Pacific/Auckland",
  ];

  function detectTimezone() {
    try {
      const tz = Intl.DateTimeFormat().resolvedOptions().timeZone;
      return tz && tz.trim() ? tz.trim() : "UTC";
    } catch {
      return "UTC";
    }
  }

  function isValidTimezone(tz) {
    if (!tz || typeof tz !== "string") {
      return false;
    }
    try {
      Intl.DateTimeFormat(undefined, { timeZone: tz });
      return true;
    } catch {
      return false;
    }
  }

  function populateTimezoneOptions() {
    if (!registerTimezoneList) {
      return;
    }
    let zones = fallbackTimezones;
    if (typeof Intl.supportedValuesOf === "function") {
      try {
        const supported = Intl.supportedValuesOf("timeZone");
        if (Array.isArray(supported) && supported.length > 0) {
          zones = supported;
        }
      } catch {
        zones = fallbackTimezones;
      }
    }
    const detected = detectTimezone();
    const seen = new Set();
    const allZones = [detected, "UTC", ...zones];
    registerTimezoneList.innerHTML = "";
    allZones.forEach((tz) => {
      if (!tz || seen.has(tz)) {
        return;
      }
      seen.add(tz);
      const option = document.createElement("option");
      option.value = tz;
      registerTimezoneList.appendChild(option);
    });
  }

  function setChatError(message) {
    if (!chatFeedback) {
      return;
    }
    chatFeedback.textContent = message;
    chatFeedback.classList.remove("hidden");
  }

  function clearChatError() {
    if (!chatFeedback) {
      return;
    }
    chatFeedback.textContent = "";
    chatFeedback.classList.add("hidden");
  }

  function setAuthTab(mode) {
    const isRegister = mode === "register";
    tabSignin.classList.toggle("active", !isRegister);
    tabSignin.setAttribute("aria-selected", String(!isRegister));
    tabRegister.classList.toggle("active", isRegister);
    tabRegister.setAttribute("aria-selected", String(isRegister));
    signinForm.classList.toggle("hidden", isRegister);
    registerForm.classList.toggle("hidden", !isRegister);
    if (isRegister && !registerTimezoneInput.value.trim()) {
      registerTimezoneInput.value = detectTimezone();
    }
  }

  function closeMembersPanel() {
    membersPanel.classList.add("hidden");
    membersBtn.setAttribute("aria-expanded", "false");
    inviteFeedback.textContent = "";
    inviteFeedback.className = "feedback";
  }

  function closeProviderPanel() {
    providerPanel.classList.add("hidden");
    providerBtn.setAttribute("aria-expanded", "false");
    providerFeedback.textContent = "";
    providerFeedback.className = "feedback";
  }

  function closePreferencesPanel() {
    if (!preferencesPanel) {
      return;
    }
    preferencesPanel.classList.add("hidden");
    preferencesBtn.setAttribute("aria-expanded", "false");
    prefFeedback.textContent = "";
    prefFeedback.className = "feedback";
    stapleFeedback.textContent = "";
    stapleFeedback.className = "feedback";
  }

  function closeRecipesPanel() {
    if (!recipesPanel) {
      return;
    }
    recipesPanel.classList.add("hidden");
    recipesBtn.setAttribute("aria-expanded", "false");
    recipeImportFeedback.textContent = "";
    recipeImportFeedback.className = "feedback";
    recipeFeedback.textContent = "";
    recipeFeedback.className = "feedback";
  }

  function showSignIn() {
    chatView.classList.add("hidden");
    signinView.classList.remove("hidden");
    closeMembersPanel();
    closeProviderPanel();
    closePreferencesPanel();
    closeRecipesPanel();
    clearChatError();
    clearMessages();
  }

  function showChat(messages) {
    signinView.classList.add("hidden");
    chatView.classList.remove("hidden");
    clearChatError();
    renderMessages(messages);
    chatInput.focus();
  }

  function clearMessages() {
    const items = messageList.querySelectorAll(".message");
    items.forEach((el) => el.remove());
    emptyState.classList.remove("hidden");
  }

  function appendMessage(msg) {
    emptyState.classList.add("hidden");
    const el = document.createElement("div");
    el.className = "message " + (msg.role === "user" ? "user" : "assistant");
    el.textContent = msg.content;
    messageList.appendChild(el);
    messageList.scrollTop = messageList.scrollHeight;
  }

  function renderMessages(messages) {
    clearMessages();
    if (!Array.isArray(messages) || messages.length === 0) {
      return;
    }
    messages.forEach(appendMessage);
  }

  async function loadSession() {
    try {
      const res = await fetch("/api/messages", { credentials: "same-origin" });
      if (res.status === 401) {
        showSignIn();
        return;
      }
      if (!res.ok) {
        showSignIn();
        return;
      }
      const data = await res.json();
      showChat(data.messages || []);
    } catch {
      showSignIn();
    }
  }

  signinForm.addEventListener("submit", async (event) => {
    event.preventDefault();
    signinFeedback.textContent = "";
    signinFeedback.className = "feedback";

    const email = emailInput.value.trim();
    if (!email) {
      signinFeedback.textContent = "Please enter your email address.";
      signinFeedback.classList.add("error");
      return;
    }

    signinSubmit.disabled = true;
    try {
      const res = await fetch("/auth/magic-link", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ email }),
      });
      const data = await res.json().catch(() => ({}));
      if (!res.ok) {
        signinFeedback.textContent = data.error || "Could not send magic link.";
        signinFeedback.classList.add("error");
      } else {
        signinFeedback.textContent =
          data.message || "Check your email for a sign-in link.";
        signinFeedback.classList.add("success");
        emailInput.value = "";
      }
    } catch {
      signinFeedback.textContent = "Network error. Please try again.";
      signinFeedback.classList.add("error");
    } finally {
      signinSubmit.disabled = false;
    }
  });

  chatForm.addEventListener("submit", async (event) => {
    event.preventDefault();
    clearChatError();
    const text = chatInput.value.trim();
    if (!text) {
      return;
    }

    chatInput.disabled = true;
    chatSubmit.disabled = true;
    const pending = showPending();
    try {
      const res = await fetch("/api/chat", {
        method: "POST",
        credentials: "same-origin",
        headers: {
          "Content-Type": "application/json",
          Accept: "text/event-stream, application/json",
        },
        body: JSON.stringify({ message: text }),
      });
      if (res.status === 401) {
        showSignIn();
        return;
      }
      const contentType = res.headers.get("Content-Type") || "";
      let data;
      if (res.ok && contentType.startsWith("text/event-stream") && res.body) {
        data = await readChatStream(res.body, (tokens) => updatePending(pending, tokens));
      } else {
        data = await res.json().catch(() => ({}));
        if (!res.ok && !data.error) {
          data.error = "Could not send message. Please try again.";
        }
      }
      if (data.error) {
        setChatError(data.error);
        return;
      }
      chatInput.value = "";
      pending.remove();
      if (data.message) {
        appendMessage(data.message);
      }
      if (data.reply) {
        appendMessage(data.reply);
      }
    } catch {
      setChatError("Network error. Please try again.");
    } finally {
      pending.remove();
      chatInput.disabled = false;
      chatSubmit.disabled = false;
      chatInput.focus();
    }
  });

  // showPending adds a "Thinking…" bubble that stays until the reply or an error arrives.
  function showPending() {
    emptyState.classList.add("hidden");
    const el = document.createElement("div");
    el.className = "message assistant pending";
    el.setAttribute("role", "status");
    el.textContent = "Thinking…";
    messageList.appendChild(el);
    messageList.scrollTop = messageList.scrollHeight;
    return el;
  }

  function updatePending(el, tokens) {
    el.textContent = "Thinking… (" + tokens + (tokens === 1 ? " token)" : " tokens)");
  }

  // readChatStream reads the Server-Sent Events POST /api/chat sends to a client that accepts
  // text/event-stream. It calls onProgress for each progress event and resolves with the reply
  // event's body, or with { error } from an error event or a stream that ends without a reply.
  async function readChatStream(body, onProgress) {
    const reader = body.getReader();
    const decoder = new TextDecoder();
    let buffer = "";
    for (;;) {
      const { value, done } = await reader.read();
      buffer += decoder.decode(value || new Uint8Array(), { stream: !done });
      let boundary;
      while ((boundary = buffer.indexOf("\n\n")) >= 0) {
        const raw = buffer.slice(0, boundary);
        buffer = buffer.slice(boundary + 2);
        let name = "message";
        let data = "";
        raw.split("\n").forEach((line) => {
          if (line.startsWith("event:")) {
            name = line.slice(6).trim();
          } else if (line.startsWith("data:")) {
            data += line.slice(5).trim();
          }
        });
        let payload;
        try {
          payload = JSON.parse(data);
        } catch {
          continue;
        }
        if (name === "progress" && typeof payload.tokens === "number") {
          onProgress(payload.tokens);
        } else if (name === "reply") {
          reader.cancel().catch(() => {});
          return payload;
        } else if (name === "error") {
          reader.cancel().catch(() => {});
          return { error: payload.error || "Could not send message. Please try again." };
        }
      }
      if (done) {
        return { error: "The reply was interrupted. Please try again." };
      }
    }
  }

  tabSignin.addEventListener("click", () => setAuthTab("signin"));
  tabRegister.addEventListener("click", () => setAuthTab("register"));

  registerForm.addEventListener("submit", async (event) => {
    event.preventDefault();
    registerFeedback.textContent = "";
    registerFeedback.className = "feedback";

    const householdName = registerHouseholdInput.value.trim();
    const memberName = registerMemberInput.value.trim();
    const email = registerEmailInput.value.trim();
    const timezone = registerTimezoneInput.value.trim() || detectTimezone();

    if (!householdName) {
      registerFeedback.textContent = "Please enter a household name.";
      registerFeedback.classList.add("error");
      return;
    }
    if (!memberName) {
      registerFeedback.textContent = "Please enter your name.";
      registerFeedback.classList.add("error");
      return;
    }
    if (!email) {
      registerFeedback.textContent = "Please enter your email address.";
      registerFeedback.classList.add("error");
      return;
    }
    if (!isValidTimezone(timezone)) {
      registerFeedback.textContent =
        "Please enter a valid IANA timezone (for example, America/New_York or UTC).";
      registerFeedback.classList.add("error");
      return;
    }

    registerSubmit.disabled = true;
    try {
      const res = await fetch("/auth/register", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          household_name: householdName,
          member_name: memberName,
          email,
          timezone,
        }),
      });
      const data = await res.json().catch(() => ({}));
      if (!res.ok) {
        registerFeedback.textContent = data.error || "Could not create household.";
        registerFeedback.classList.add("error");
      } else {
        registerFeedback.textContent =
          data.message || "If your details are valid, a sign-in link has been sent.";
        registerFeedback.classList.add("success");
        registerForm.reset();
        registerTimezoneInput.value = detectTimezone();
      }
    } catch {
      registerFeedback.textContent = "Network error. Please try again.";
      registerFeedback.classList.add("error");
    } finally {
      registerSubmit.disabled = false;
    }
  });

  function renderMembers(members) {
    membersList.innerHTML = "";
    if (!Array.isArray(members) || members.length === 0) {
      const li = document.createElement("li");
      li.className = "member-item muted";
      li.textContent = "No members found.";
      membersList.appendChild(li);
      return;
    }
    members.forEach((m) => {
      const li = document.createElement("li");
      li.className = "member-item";
      li.textContent = m.name;
      membersList.appendChild(li);
    });
  }

  async function loadMembers() {
    try {
      const res = await fetch("/api/members", { credentials: "same-origin" });
      if (res.status === 401) {
        showSignIn();
        return;
      }
      if (!res.ok) {
        return;
      }
      const data = await res.json();
      renderMembers(data.members || []);
    } catch {
      // Ignore transient network errors when refreshing member list.
    }
  }

  membersBtn.addEventListener("click", () => {
    const opening = membersPanel.classList.contains("hidden");
    if (opening) {
      closeProviderPanel();
      closePreferencesPanel();
      closeRecipesPanel();
    }
    membersPanel.classList.toggle("hidden", !opening);
    membersBtn.setAttribute("aria-expanded", String(opening));
    if (opening) {
      loadMembers();
    }
  });

  const preferenceCategoryLabels = {
    allergy: "Allergy",
    dietary_restriction: "Dietary restriction",
    dislike: "Dislike",
    cuisine: "Cuisine",
    budget: "Budget",
    cooking_time: "Cooking time",
  };

  function syncPreferenceStrengthField() {
    const isSoft = prefKindSelect.value === "soft";
    prefStrengthField.classList.toggle("hidden", !isSoft);
    prefStrengthSelect.disabled = !isSoft;
  }

  function populatePreferenceMembers(members) {
    const previous = prefMemberSelect.value;
    prefMemberSelect.innerHTML = "";
    const hhOpt = document.createElement("option");
    hhOpt.value = "";
    hhOpt.textContent = "Whole household";
    prefMemberSelect.appendChild(hhOpt);
    (members || []).forEach((m) => {
      const opt = document.createElement("option");
      opt.value = m.id;
      opt.textContent = m.name;
      prefMemberSelect.appendChild(opt);
    });
    if ([...prefMemberSelect.options].some((o) => o.value === previous)) {
      prefMemberSelect.value = previous;
    }
  }

  function renderPreferences(preferences) {
    preferencesList.innerHTML = "";
    if (!Array.isArray(preferences) || preferences.length === 0) {
      const li = document.createElement("li");
      li.className = "member-item muted";
      li.textContent = "No preferences set yet.";
      preferencesList.appendChild(li);
      return;
    }
    preferences.forEach((p) => {
      const li = document.createElement("li");
      li.className = "pref-item";

      const badge = document.createElement("span");
      badge.className = "pref-badge " + (p.kind === "hard" ? "pref-badge-hard" : "pref-badge-soft");
      badge.textContent = p.kind === "hard" ? "Hard" : "Soft " + (p.strength || "") + "/5";

      const text = document.createElement("span");
      text.className = "pref-text";
      const scope = p.member_name || (p.member_id ? "Member" : "Household");
      const categoryLabel = preferenceCategoryLabels[p.category] || p.category;
      text.textContent = scope + " · " + categoryLabel + ": " + p.value;

      const removeBtn = document.createElement("button");
      removeBtn.type = "button";
      removeBtn.className = "chip-remove";
      removeBtn.setAttribute("aria-label", "Remove preference " + p.value);
      removeBtn.textContent = "×";
      removeBtn.addEventListener("click", async () => {
        removeBtn.disabled = true;
        prefFeedback.textContent = "";
        prefFeedback.className = "feedback";
        try {
          const res = await fetch("/api/preferences/" + encodeURIComponent(p.id), {
            method: "DELETE",
            credentials: "same-origin",
          });
          if (res.status === 401) {
            showSignIn();
            return;
          }
          if (!res.ok) {
            const data = await res.json().catch(() => ({}));
            prefFeedback.textContent = data.error || "Could not remove preference.";
            prefFeedback.className = "feedback error";
            removeBtn.disabled = false;
            return;
          }
          await loadPreferences();
        } catch {
          prefFeedback.textContent = "Network error. Please try again.";
          prefFeedback.className = "feedback error";
          removeBtn.disabled = false;
        }
      });

      li.appendChild(badge);
      li.appendChild(text);
      li.appendChild(removeBtn);
      preferencesList.appendChild(li);
    });
  }

  function renderStaples(staples) {
    staplesList.innerHTML = "";
    if (!Array.isArray(staples) || staples.length === 0) {
      const li = document.createElement("li");
      li.className = "member-item muted";
      li.textContent = "No staples configured yet.";
      staplesList.appendChild(li);
      return;
    }
    staples.forEach((s) => {
      const li = document.createElement("li");
      li.className = "member-item chip-item";

      const label = document.createElement("span");
      label.textContent = s.name;

      const removeBtn = document.createElement("button");
      removeBtn.type = "button";
      removeBtn.className = "chip-remove";
      removeBtn.setAttribute("aria-label", "Remove staple " + s.name);
      removeBtn.textContent = "×";
      removeBtn.addEventListener("click", async () => {
        removeBtn.disabled = true;
        stapleFeedback.textContent = "";
        stapleFeedback.className = "feedback";
        try {
          const res = await fetch("/api/staples/" + encodeURIComponent(s.id), {
            method: "DELETE",
            credentials: "same-origin",
          });
          if (res.status === 401) {
            showSignIn();
            return;
          }
          if (!res.ok) {
            const data = await res.json().catch(() => ({}));
            stapleFeedback.textContent = data.error || "Could not remove staple.";
            stapleFeedback.className = "feedback error";
            removeBtn.disabled = false;
            return;
          }
          await loadStaples();
        } catch {
          stapleFeedback.textContent = "Network error. Please try again.";
          stapleFeedback.className = "feedback error";
          removeBtn.disabled = false;
        }
      });

      li.appendChild(label);
      li.appendChild(removeBtn);
      staplesList.appendChild(li);
    });
  }

  async function loadPreferences() {
    try {
      const res = await fetch("/api/preferences", { credentials: "same-origin" });
      if (res.status === 401) {
        showSignIn();
        return;
      }
      if (!res.ok) {
        return;
      }
      const data = await res.json();
      renderPreferences(data.preferences || []);
    } catch {
      // Ignore transient network errors when refreshing preferences.
    }
  }

  async function loadStaples() {
    try {
      const res = await fetch("/api/staples", { credentials: "same-origin" });
      if (res.status === 401) {
        showSignIn();
        return;
      }
      if (!res.ok) {
        return;
      }
      const data = await res.json();
      renderStaples(data.staples || []);
    } catch {
      // Ignore transient network errors when refreshing staples.
    }
  }

  async function loadPreferencePanelMembers() {
    try {
      const res = await fetch("/api/members", { credentials: "same-origin" });
      if (res.status === 401) {
        showSignIn();
        return;
      }
      if (!res.ok) {
        return;
      }
      const data = await res.json();
      populatePreferenceMembers(data.members || []);
    } catch {
      // Ignore transient network errors.
    }
  }

  if (preferencesBtn) {
    preferencesBtn.addEventListener("click", () => {
      const opening = preferencesPanel.classList.contains("hidden");
      if (opening) {
        closeMembersPanel();
        closeProviderPanel();
        closeRecipesPanel();
      }
      preferencesPanel.classList.toggle("hidden", !opening);
      preferencesBtn.setAttribute("aria-expanded", String(opening));
      if (opening) {
        syncPreferenceStrengthField();
        loadPreferencePanelMembers();
        loadPreferences();
        loadStaples();
      }
    });

    prefKindSelect.addEventListener("change", syncPreferenceStrengthField);

    preferenceForm.addEventListener("submit", async (event) => {
      event.preventDefault();
      prefFeedback.textContent = "";
      prefFeedback.className = "feedback";

      const value = prefValueInput.value.trim();
      if (!value) {
        prefFeedback.textContent = "Please enter a preference value.";
        prefFeedback.classList.add("error");
        return;
      }

      const kind = prefKindSelect.value;
      const payload = {
        member_id: prefMemberSelect.value,
        kind,
        category: prefCategorySelect.value,
        value,
      };
      if (kind === "soft") {
        payload.strength = Number.parseInt(prefStrengthSelect.value, 10) || 3;
      }

      prefSubmit.disabled = true;
      try {
        const res = await fetch("/api/preferences", {
          method: "POST",
          credentials: "same-origin",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify(payload),
        });
        if (res.status === 401) {
          showSignIn();
          return;
        }
        const data = await res.json().catch(() => ({}));
        if (!res.ok) {
          prefFeedback.textContent = data.error || "Could not save preference.";
          prefFeedback.classList.add("error");
        } else {
          prefValueInput.value = "";
          prefFeedback.textContent = "Preference saved.";
          prefFeedback.classList.add("success");
          await loadPreferences();
        }
      } catch {
        prefFeedback.textContent = "Network error. Please try again.";
        prefFeedback.classList.add("error");
      } finally {
        prefSubmit.disabled = false;
      }
    });

    stapleForm.addEventListener("submit", async (event) => {
      event.preventDefault();
      stapleFeedback.textContent = "";
      stapleFeedback.className = "feedback";

      const name = stapleNameInput.value.trim();
      if (!name) {
        stapleFeedback.textContent = "Please enter a staple ingredient name.";
        stapleFeedback.classList.add("error");
        return;
      }

      stapleSubmit.disabled = true;
      try {
        const res = await fetch("/api/staples", {
          method: "POST",
          credentials: "same-origin",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ name }),
        });
        if (res.status === 401) {
          showSignIn();
          return;
        }
        const data = await res.json().catch(() => ({}));
        if (!res.ok) {
          stapleFeedback.textContent = data.error || "Could not save staple.";
          stapleFeedback.classList.add("error");
        } else {
          stapleNameInput.value = "";
          stapleFeedback.textContent = "Staple added.";
          stapleFeedback.classList.add("success");
          await loadStaples();
        }
      } catch {
        stapleFeedback.textContent = "Network error. Please try again.";
        stapleFeedback.classList.add("error");
      } finally {
        stapleSubmit.disabled = false;
      }
    });
  }

  let currentProviderSource = "none";

  function renderProvider(data) {
    if (Array.isArray(data.presets) && data.presets.length > 0) {
      const nextMap = {};
      providerSelect.innerHTML = "";
      data.presets.forEach((p) => {
        nextMap[p.name] = p.base_url || "";
        const opt = document.createElement("option");
        opt.value = p.name;
        opt.textContent = p.label || p.name;
        providerSelect.appendChild(opt);
      });
      presetBaseURLs = nextMap;
    }

    const source = data.source || "none";
    currentProviderSource = source;
    const summaryParts = [];
    if (data.provider) {
      summaryParts.push(data.provider);
    }
    if (data.model) {
      summaryParts.push(data.model);
    }
    const detail = summaryParts.length > 0 ? " (" + summaryParts.join(" · ") + ")" : "";

    if (source === "household") {
      providerStatus.textContent = "Active — Household" + detail;
      providerReset.classList.remove("hidden");
    } else if (source === "deployment") {
      providerStatus.textContent = "Active — Deployment default" + detail;
      providerReset.classList.add("hidden");
    } else {
      providerStatus.textContent = "Not configured";
      providerReset.classList.add("hidden");
    }

    const selectedProvider = data.provider || "openai";
    if (Object.prototype.hasOwnProperty.call(presetBaseURLs, selectedProvider)) {
      providerSelect.value = selectedProvider;
    } else {
      providerSelect.value = "custom";
    }
    providerBaseUrlInput.value = data.base_url || presetBaseURLs[providerSelect.value] || "";
    providerModelInput.value = data.model || "";
    providerApiKeyRefInput.value = data.api_key_ref || "";
    providerTimeoutInput.value = data.timeout_seconds ? String(data.timeout_seconds) : "";
  }

  async function loadProvider() {
    try {
      const res = await fetch("/api/provider", { credentials: "same-origin" });
      if (res.status === 401) {
        showSignIn();
        return;
      }
      if (!res.ok) {
        const data = await res.json().catch(() => ({}));
        providerFeedback.textContent = data.error || "Could not load model provider.";
        providerFeedback.className = "feedback error";
        return;
      }
      const data = await res.json();
      renderProvider(data);
    } catch {
      providerFeedback.textContent = "Network error. Please try again.";
      providerFeedback.className = "feedback error";
    }
  }

  function parseCommaTags(raw) {
    return raw
      .split(",")
      .map((s) => s.trim())
      .filter(Boolean);
  }

  function renderRecipes(recipes) {
    recipesList.innerHTML = "";
    if (!Array.isArray(recipes) || recipes.length === 0) {
      const li = document.createElement("li");
      li.className = "member-item muted";
      li.textContent = "No recipes saved yet. Import one from a URL or add one below.";
      recipesList.appendChild(li);
      return;
    }
    recipes.forEach((rec) => {
      const li = document.createElement("li");
      li.className = "recipe-card";

      const header = document.createElement("div");
      header.className = "recipe-card-header";

      const titleWrap = document.createElement("div");
      titleWrap.className = "recipe-card-title";
      const badge = document.createElement("span");
      badge.className = "pref-badge pref-badge-soft";
      badge.textContent = (rec.source && rec.source.type) || "manual";
      const titleEl = document.createElement("strong");
      titleEl.textContent = rec.title;
      const metaEl = document.createElement("span");
      metaEl.className = "recipe-meta";
      let meta = rec.portions + (rec.portions === 1 ? " serving" : " servings");
      if (rec.source && rec.source.author) {
        meta += " · " + rec.source.author;
      }
      metaEl.textContent = meta;
      titleWrap.appendChild(badge);
      titleWrap.appendChild(titleEl);
      titleWrap.appendChild(metaEl);

      const removeBtn = document.createElement("button");
      removeBtn.type = "button";
      removeBtn.className = "chip-remove";
      removeBtn.setAttribute("aria-label", "Remove recipe " + rec.title);
      removeBtn.textContent = "×";
      removeBtn.addEventListener("click", async () => {
        removeBtn.disabled = true;
        try {
          const res = await fetch("/api/recipes/" + encodeURIComponent(rec.id), {
            method: "DELETE",
            credentials: "same-origin",
          });
          if (res.status === 401) {
            showSignIn();
            return;
          }
          if (res.ok) {
            await loadRecipes();
          } else {
            removeBtn.disabled = false;
          }
        } catch {
          removeBtn.disabled = false;
        }
      });

      header.appendChild(titleWrap);
      header.appendChild(removeBtn);
      li.appendChild(header);

      const details = document.createElement("details");
      details.className = "recipe-details";
      const summary = document.createElement("summary");
      summary.textContent =
        (rec.ingredients ? rec.ingredients.length : 0) +
        " ingredients · " +
        (rec.instructions ? rec.instructions.length : 0) +
        " steps";
      details.appendChild(summary);

      if (rec.description) {
        const desc = document.createElement("p");
        desc.className = "recipe-desc";
        desc.textContent = rec.description;
        details.appendChild(desc);
      }

      if (Array.isArray(rec.ingredients) && rec.ingredients.length > 0) {
        const ingList = document.createElement("ul");
        ingList.className = "recipe-sublist";
        rec.ingredients.forEach((ing) => {
          const item = document.createElement("li");
          const unitPart = ing.unit ? " " + ing.unit : "";
          item.textContent = ing.quantity + unitPart + " " + ing.name;
          ingList.appendChild(item);
        });
        details.appendChild(ingList);
      }

      if (Array.isArray(rec.instructions) && rec.instructions.length > 0) {
        const stepList = document.createElement("ol");
        stepList.className = "recipe-sublist";
        rec.instructions.forEach((step) => {
          const item = document.createElement("li");
          item.textContent = step;
          stepList.appendChild(item);
        });
        details.appendChild(stepList);
      }

      if (rec.source && rec.source.source_url) {
        const srcP = document.createElement("p");
        srcP.className = "recipe-source-url";
        srcP.textContent = "Source: " + rec.source.source_url;
        details.appendChild(srcP);
      }

      li.appendChild(details);
      recipesList.appendChild(li);
    });
  }

  async function loadRecipes() {
    try {
      const res = await fetch("/api/recipes", { credentials: "same-origin" });
      if (res.status === 401) {
        showSignIn();
        return;
      }
      if (!res.ok) {
        return;
      }
      const data = await res.json();
      renderRecipes(data.recipes || []);
    } catch {
      // Ignore transient network errors.
    }
  }

  if (recipesBtn) {
    recipesBtn.addEventListener("click", () => {
      const opening = recipesPanel.classList.contains("hidden");
      if (opening) {
        closeMembersPanel();
        closeProviderPanel();
        closePreferencesPanel();
      }
      recipesPanel.classList.toggle("hidden", !opening);
      recipesBtn.setAttribute("aria-expanded", String(opening));
      if (opening) {
        loadRecipes();
      }
    });

    recipeImportForm.addEventListener("submit", async (event) => {
      event.preventDefault();
      recipeImportFeedback.textContent = "";
      recipeImportFeedback.className = "feedback";

      const url = recipeImportUrlInput.value.trim();
      if (!url) {
        recipeImportFeedback.textContent = "Please enter a recipe URL to import.";
        recipeImportFeedback.classList.add("error");
        return;
      }

      recipeImportSubmit.disabled = true;
      recipeImportFeedback.textContent = "Importing recipe…";
      try {
        const res = await fetch("/api/recipes/import", {
          method: "POST",
          credentials: "same-origin",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ url }),
        });
        if (res.status === 401) {
          showSignIn();
          return;
        }
        const data = await res.json().catch(() => ({}));
        if (!res.ok) {
          recipeImportFeedback.textContent = data.error || "Could not import recipe.";
          recipeImportFeedback.className = "feedback error";
        } else {
          recipeImportUrlInput.value = "";
          const title = (data.recipe && data.recipe.title) || "Recipe";
          recipeImportFeedback.textContent = 'Imported "' + title + '".';
          recipeImportFeedback.className = "feedback success";
          await loadRecipes();
        }
      } catch {
        recipeImportFeedback.textContent = "Network error. Please try again.";
        recipeImportFeedback.className = "feedback error";
      } finally {
        recipeImportSubmit.disabled = false;
      }
    });

    recipeForm.addEventListener("submit", async (event) => {
      event.preventDefault();
      recipeFeedback.textContent = "";
      recipeFeedback.className = "feedback";

      const title = recipeTitleInput.value.trim();
      const portions = Number.parseInt(recipePortionsInput.value, 10) || 2;
      const ingredients_text = recipeIngredientsInput.value.trim();
      const instructions_text = recipeInstructionsInput.value.trim();
      if (!title || !ingredients_text || !instructions_text) {
        recipeFeedback.textContent = "Title, ingredients, and instructions are required.";
        recipeFeedback.classList.add("error");
        return;
      }

      recipeSubmit.disabled = true;
      try {
        const res = await fetch("/api/recipes", {
          method: "POST",
          credentials: "same-origin",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({
            title,
            description: recipeDescriptionInput.value.trim(),
            portions,
            ingredients_text,
            instructions_text,
            satisfies: parseCommaTags(recipeSatisfiesInput.value),
            conflicts: parseCommaTags(recipeConflictsInput.value),
          }),
        });
        if (res.status === 401) {
          showSignIn();
          return;
        }
        const data = await res.json().catch(() => ({}));
        if (!res.ok) {
          recipeFeedback.textContent = data.error || "Could not save recipe.";
          recipeFeedback.classList.add("error");
        } else {
          recipeForm.reset();
          recipePortionsInput.value = "2";
          recipeFeedback.textContent = 'Saved "' + title + '".';
          recipeFeedback.classList.add("success");
          await loadRecipes();
        }
      } catch {
        recipeFeedback.textContent = "Network error. Please try again.";
        recipeFeedback.classList.add("error");
      } finally {
        recipeSubmit.disabled = false;
      }
    });
  }

  providerBtn.addEventListener("click", () => {
    const opening = providerPanel.classList.contains("hidden");
    if (opening) {
      closeMembersPanel();
      closePreferencesPanel();
      closeRecipesPanel();
    }
    providerPanel.classList.toggle("hidden", !opening);
    providerBtn.setAttribute("aria-expanded", String(opening));
    if (opening) {
      providerFeedback.textContent = "";
      providerFeedback.className = "feedback";
      loadProvider();
    }
  });

  providerSelect.addEventListener("change", () => {
    const presetURL = presetBaseURLs[providerSelect.value];
    if (typeof presetURL === "string") {
      providerBaseUrlInput.value = presetURL;
    }
  });

  providerForm.addEventListener("submit", async (event) => {
    event.preventDefault();
    providerFeedback.textContent = "";
    providerFeedback.className = "feedback";

    const provider = providerSelect.value;
    const base_url = providerBaseUrlInput.value.trim();
    const model = providerModelInput.value.trim();
    const api_key_ref = providerApiKeyRefInput.value.trim();
    const timeoutText = providerTimeoutInput.value.trim();
    const timeout_seconds = timeoutText === "" ? 0 : Number(timeoutText);

    if (!model) {
      providerFeedback.textContent = "Please enter a model name.";
      providerFeedback.classList.add("error");
      return;
    }
    if (!api_key_ref && provider !== "custom") {
      providerFeedback.textContent = "Please enter an API key reference.";
      providerFeedback.classList.add("error");
      return;
    }
    if (!Number.isInteger(timeout_seconds) || timeout_seconds < 0 || timeout_seconds > 600) {
      providerFeedback.textContent = "Timeout must be a whole number of seconds from 0 to 600.";
      providerFeedback.classList.add("error");
      return;
    }

    providerSubmit.disabled = true;
    providerTest.disabled = true;
    providerReset.disabled = true;
    try {
      const res = await fetch("/api/provider", {
        method: "PUT",
        credentials: "same-origin",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ provider, base_url, model, api_key_ref, timeout_seconds }),
      });
      if (res.status === 401) {
        showSignIn();
        return;
      }
      const data = await res.json().catch(() => ({}));
      if (!res.ok) {
        providerFeedback.textContent = data.error || "Could not save model provider.";
        providerFeedback.classList.add("error");
      } else {
        renderProvider(data);
        providerFeedback.textContent = "Household model provider saved.";
        providerFeedback.classList.add("success");
      }
    } catch {
      providerFeedback.textContent = "Network error. Please try again.";
      providerFeedback.classList.add("error");
    } finally {
      providerSubmit.disabled = false;
      providerTest.disabled = false;
      providerReset.disabled = false;
    }
  });

  providerTest.addEventListener("click", async () => {
    providerFeedback.textContent = "Testing connection…";
    providerFeedback.className = "feedback";

    const provider = providerSelect.value;
    const base_url = providerBaseUrlInput.value.trim();
    const model = providerModelInput.value.trim();
    const api_key_ref = providerApiKeyRefInput.value.trim();

    const hasKeyRef = api_key_ref.length > 0;
    const isCustomForm = provider === "custom" && currentProviderSource !== "deployment" && (model || base_url);
    const payload =
      hasKeyRef || isCustomForm || (currentProviderSource === "none" && (model || base_url))
        ? { provider, base_url, model, api_key_ref }
        : {};

    providerSubmit.disabled = true;
    providerTest.disabled = true;
    providerReset.disabled = true;
    try {
      const res = await fetch("/api/provider/test", {
        method: "POST",
        credentials: "same-origin",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(payload),
      });
      if (res.status === 401) {
        showSignIn();
        return;
      }
      const data = await res.json().catch(() => ({}));
      if (res.ok && data.ok) {
        const modelLabel = data.model || model || "model";
        const latencyLabel = typeof data.latency_ms === "number" ? data.latency_ms + " ms" : "";
        const details = latencyLabel ? modelLabel + ", " + latencyLabel : modelLabel;
        providerFeedback.textContent = "Connection succeeded (" + details + ").";
        providerFeedback.className = "feedback success";
      } else {
        providerFeedback.textContent = data.error || "Connection test failed.";
        providerFeedback.className = "feedback error";
      }
    } catch {
      providerFeedback.textContent = "Network error. Please try again.";
      providerFeedback.className = "feedback error";
    } finally {
      providerSubmit.disabled = false;
      providerTest.disabled = false;
      providerReset.disabled = false;
    }
  });

  providerReset.addEventListener("click", async () => {
    providerFeedback.textContent = "";
    providerFeedback.className = "feedback";
    providerSubmit.disabled = true;
    providerTest.disabled = true;
    providerReset.disabled = true;
    try {
      const res = await fetch("/api/provider", {
        method: "DELETE",
        credentials: "same-origin",
      });
      if (res.status === 401) {
        showSignIn();
        return;
      }
      const data = await res.json().catch(() => ({}));
      if (!res.ok) {
        providerFeedback.textContent = data.error || "Could not reset model provider.";
        providerFeedback.classList.add("error");
      } else {
        renderProvider(data);
        providerFeedback.textContent =
          data.source === "none"
            ? "Household model provider cleared."
            : "Reverted to deployment default.";
        providerFeedback.classList.add("success");
      }
    } catch {
      providerFeedback.textContent = "Network error. Please try again.";
      providerFeedback.classList.add("error");
    } finally {
      providerSubmit.disabled = false;
      providerTest.disabled = false;
      providerReset.disabled = false;
    }
  });

  inviteForm.addEventListener("submit", async (event) => {
    event.preventDefault();
    inviteFeedback.textContent = "";
    inviteFeedback.className = "feedback";

    const name = inviteNameInput.value.trim();
    const email = inviteEmailInput.value.trim();
    if (!name) {
      inviteFeedback.textContent = "Please enter the member's name.";
      inviteFeedback.classList.add("error");
      return;
    }
    if (!email) {
      inviteFeedback.textContent = "Please enter the member's email address.";
      inviteFeedback.classList.add("error");
      return;
    }

    inviteSubmit.disabled = true;
    try {
      const res = await fetch("/api/members", {
        method: "POST",
        credentials: "same-origin",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ name, email }),
      });
      if (res.status === 401) {
        showSignIn();
        return;
      }
      const data = await res.json().catch(() => ({}));
      if (!res.ok) {
        inviteFeedback.textContent = data.error || "Could not invite member.";
        inviteFeedback.classList.add("error");
      } else {
        inviteFeedback.textContent =
          data.message || "Member invited and sign-in link sent.";
        inviteFeedback.classList.add("success");
        inviteNameInput.value = "";
        inviteEmailInput.value = "";
        await loadMembers();
      }
    } catch {
      inviteFeedback.textContent = "Network error. Please try again.";
      inviteFeedback.classList.add("error");
    } finally {
      inviteSubmit.disabled = false;
    }
  });

  logoutBtn.addEventListener("submit", (e) => e.preventDefault());
  logoutBtn.addEventListener("click", async () => {
    await fetch("/auth/logout", {
      method: "POST",
      credentials: "same-origin",
    }).catch(() => {});
    showSignIn();
  });

  document.addEventListener("DOMContentLoaded", () => {
    populateTimezoneOptions();
    registerTimezoneInput.value = detectTimezone();
    loadSession();
  });
})();
