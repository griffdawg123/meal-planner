(function () {
  "use strict";

  const signinView = document.getElementById("signin-view");
  const chatView = document.getElementById("chat-view");
  const signinForm = document.getElementById("signin-form");
  const emailInput = document.getElementById("email-input");
  const signinSubmit = document.getElementById("signin-submit");
  const signinFeedback = document.getElementById("signin-feedback");
  const messageList = document.getElementById("message-list");
  const emptyState = document.getElementById("empty-state");
  const chatForm = document.getElementById("chat-form");
  const chatInput = document.getElementById("chat-input");
  const chatSubmit = document.getElementById("chat-submit");
  const logoutBtn = document.getElementById("logout-btn");

  function showSignIn() {
    chatView.classList.add("hidden");
    signinView.classList.remove("hidden");
    clearMessages();
  }

  function showChat(messages) {
    signinView.classList.add("hidden");
    chatView.classList.remove("hidden");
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
    const text = chatInput.value.trim();
    if (!text) {
      return;
    }

    chatInput.disabled = true;
    chatSubmit.disabled = true;
    try {
      const res = await fetch("/api/chat", {
        method: "POST",
        credentials: "same-origin",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ message: text }),
      });
      if (res.status === 401) {
        showSignIn();
        return;
      }
      if (!res.ok) {
        return;
      }
      const data = await res.json();
      chatInput.value = "";
      if (data.message) {
        appendMessage(data.message);
      }
      if (data.reply) {
        appendMessage(data.reply);
      }
    } finally {
      chatInput.disabled = false;
      chatSubmit.disabled = false;
      chatInput.focus();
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

  document.addEventListener("DOMContentLoaded", loadSession);
})();
