import { defineMessages } from "react-intl";

// Where an agreement stands, as members read it.
export const statusNames = defineMessages({
  draft: { defaultMessage: "Draft", id: "rmemNk", description: "Where an agreement stands: not sent yet" },
  sent: { defaultMessage: "Out for signature", id: "3VAlJo", description: "Where an agreement stands: sent, waiting for signatures" },
  sealing: { defaultMessage: "Signed, being sealed", id: "+vdg+U", description: "Where an agreement stands: everyone signed, the sealed copy is being made" },
  completed: { defaultMessage: "Signed and sealed", id: "5WtYo0", description: "Where an agreement stands: everyone signed and it is sealed" },
  declined: { defaultMessage: "Declined", id: "7vkPU5", description: "Where an agreement stands: a signer declined to sign it" },
  voided: { defaultMessage: "Withdrawn", id: "raHIIi", description: "Where an agreement stands: withdrawn by the organisation before it was signed" },
  expired: { defaultMessage: "Ran out of time", id: "mcxJ32", description: "Where an agreement stands: its time to be signed ran out" },
});
