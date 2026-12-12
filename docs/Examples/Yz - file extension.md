---
type: example
generated:
  by: oscarryz
  at: 2026-11-10T20:00:00+01:00
---

> freeCodeCamp.org on X: "For today's coding challenge, you'll build a little extension extractor. Given a string representing a filename, you'll return the extension of the file. Check it out on the freeCodeCamp mobile app." / X  https://x.com/freeCodeCamp/status/2120150773598245285 

```js
get_extension #(filename String, Option(String)) {
   filename.length.down_to(1).each({ 
      i Int
      filename.at(i - 1) == "." ? {
         return Some(filename.substring(i - 1)) 
      }
   })
   None(String)
}
// inferred signature
get_extension : {
   filename String
   filename.length.down_to(1).each({ 
      i Int
      filename.at(i - 1) == "." ? {
         return Some(filename.substring(i - 1)) 
      }
   })
   None(String)
}
```
      