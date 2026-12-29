// What a page says about itself in its head, in the language it is drawn in: scripts/prerender.mjs writes it over the
// English of index.html and privacy.html.
import { t } from "@/lang"

export const meta = () => ({
  title: t("agent-mesh: your coding agents as one team"),
  description: t("Say what is wrong and get back a reviewed fix. agent-mesh picks a model for each task and has the work planned, built and reviewed, on the coding plans you already pay for."),
  shared: t("Your coding agents as one team"),
  sharedDescription: t("Say what is wrong and get back a reviewed fix, built on the coding plans you already pay for."),
  sharedImage: t("The message “Some members get charged twice. Find out why and fix it.” beside the agent's answer in the app."),
  privacy: t("agent-mesh: privacy policy"),
  android: t("agent-mesh for Android"),
})
