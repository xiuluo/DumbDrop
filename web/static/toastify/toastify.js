(function (global) {
  function Toastify(options) {
    return new Toastify.prototype.init(options || {});
  }
  Toastify.prototype = {
    init: function (options) {
      this.options = Object.assign(
        {
          text: "",
          duration: 3000,
          gravity: "top",
          position: "right",
          style: {},
        },
        options
      );
      return this;
    },
    showToast: function () {
      var el = document.createElement("div");
      el.className =
        "toastify toastify-" +
        (this.options.position === "left" ? "left" : "right") +
        " toastify-" +
        (this.options.gravity === "bottom" ? "bottom" : "top");
      el.textContent = this.options.text || "";
      if (this.options.style) {
        Object.keys(this.options.style).forEach(function (k) {
          el.style[k] = this.options.style[k];
        }, this);
      }
      var existing = document.querySelectorAll(".toastify.on");
      var offset = 16;
      existing.forEach(function (node) {
        offset += node.offsetHeight + 10;
      });
      if (this.options.gravity === "bottom") {
        el.style.bottom = offset + "px";
      } else {
        el.style.top = offset + "px";
      }
      document.body.appendChild(el);
      requestAnimationFrame(function () {
        el.classList.add("on");
      });
      var remove = function () {
        el.classList.remove("on");
        setTimeout(function () {
          if (el.parentNode) el.parentNode.removeChild(el);
        }, 300);
      };
      el.addEventListener("click", remove);
      if (this.options.duration > 0) {
        setTimeout(remove, this.options.duration);
      }
      return this;
    },
  };
  Toastify.prototype.init.prototype = Toastify.prototype;
  global.Toastify = Toastify;
})(window);
