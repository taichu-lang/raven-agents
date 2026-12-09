Create a new image, or edit images generated earlier in the conversation.

Use this tool when:

- The user asks for a picture, illustration, poster, logo, icon, photo, or any other visual output.
- The user asks to change an image (ex: "make the sky purple", "remove the text", "make it landscape"), whether it was generated earlier or attached by the user. Pass the ids of the images to change in `source_media`; the ids appear next to the images as `[image id=med_...]` and in the results of earlier calls.

Do not use this tool when the user only asks about an image (ex: "what is in this picture?"); answer from the image itself.

Write `prompt` as a complete, self-contained description: the image model does not see the conversation. Include the subject, composition, style, colors, lighting, and any exact text that must appear in the image. When editing, describe the change and what must stay the same.

After the tool returns, the images are already shown to the user: do not repeat the prompt or describe the image in detail. Reply with one or two short sentences, ex: what was made and an offer to adjust it.
