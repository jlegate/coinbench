# coinbench design

Status: in progress. Live view, the exposure controls, the magnified view, RAW photos and
their JPEGs work, and the page makes and deletes profiles and sets their sampling regions,
targets and JPEG brightness. The rest, such as the grey card and calibration, is still planned.

coinbench drives a DSLR on a copy stand and turns RAW photos of coins into JPEGs
that match each other in exposure and color. It runs on the computer the camera
is plugged into, and you use it from a browser.

This covers version 1: a Canon EOS Rebel T3i (EOS 600D) on Linux.

## Goals

- Focus by hand using live view, with a magnified view.
- Set the exposure and take photos without touching the camera.
- Get the same background brightness and neutral color in every photo from one setup.
- Get the exposure right in the camera, so the JPEG needs little correction.
- Keep the RAW file as the original.

Version 1 only corrects exposure and white balance. Cropping, rotating,
background cleanup, focus stacking and uploading come later. Windows and macOS aren't
planned.

## Terms

| Term | Meaning |
|---|---|
| Setup | One combination of lens, magnification, light position and background |
| Profile | The saved settings and measurements for one setup |
| Background | The plain surface around the coin, usually white paper |
| Sampling region | The part of the background that coinbench measures |
| Grey card | A photographic card that is known to be neutral |
| Neutral | Equal red, green and blue, so no color tint |
| Photo | One RAW capture. Live view frames are not photos |
| RAW file | The camera's own file, such as a CR2 |
| Clipped | Too bright to measure, because the sensor reached its limit |
| Stop | A doubling or halving of brightness |
| Photo record | A small file beside each corrected JPEG with the settings used to make it |
| The page | The coinbench web page in your browser |

## Before you start

- Point the camera straight down from a copy stand.
- Set the mode dial to M and the lens to MF. The computer can't change either one.
- Set "Auto power off" to "Off" in the camera's menu.
- Use a continuous light, and don't move it during a session. You can tilt it to bring
  out the relief, so one side of the frame may be brighter than the other.
- Put the coin on a plain, light background. Raise the coin if you can, so its shadow
  is soft.
- Leave some bare background visible in every photo.
- Have a grey card ready for each new setup.
- If you're copying photos off the card, let it finish before you start coinbench. While
  coinbench runs, it takes the camera for itself each time you plug it in.

## Overview

```
 browser
    |  HTTP on 127.0.0.1
    v
 web server ------> calibration ------> profiles (JSON)
    |                   |
    |                   +-------------> RAW processing (LibRaw)
    v                                        ^
 camera session                              |
    |                                        |
    v                                        |
 camera driver (libgphoto2) --- RAW file ----+----> output files
    |  USB
    v
   T3i
```

It's a single Go binary with the web page embedded. libgphoto2 and LibRaw are C
libraries, called through cgo.

| Package | Job |
|---|---|
| `cmd/coinbench` | Flags, startup, shutdown |
| `internal/camera` | The `Camera` interface and a fake for tests |
| `internal/camera/gphoto` | The libgphoto2 driver |
| `internal/session` | Owns the camera, live view and commands |
| `internal/raw` | Measures and renders RAW files with LibRaw |
| `internal/sharpness` | Scores how sharp a frame is |
| `internal/calibrate` | Correction math and the exposure loop |
| `internal/profile` | Loads and saves profiles |
| `internal/output` | File names and safe writes |
| `internal/web` | HTTP handlers and the page |

cgo stays inside `gphoto` and `raw`. Everything else is plain Go and can be tested
without a camera.

## Camera

### Why libgphoto2

It supports this camera on Linux, including live view, RAW capture and settings.
The alternatives don't fit: Canon's WiFi API needs a camera with WiFi, and the
`gphoto2` command holds the USB connection for as long as it runs, so it can't
change settings during live view.

The `Camera` interface keeps libgphoto2 out of the rest of the code, so everything
else can run against a fake camera. It starts small, and grows a method only when
something needs it.

### What the T3i does

Measured on a T3i with firmware 1.0.2:

| | |
|---|---|
| Sensor | 5184x3456 pixels. Live view at 1x shows all of it |
| RAW frame | LibRaw's frame is 5202x3464 at 142,52 on the sensor. The picture that live view shows starts 10 pixels right of and 4 below its corner, and ends 8 and 4 short of its end. So a place in live view is off by up to 10 pixels in the RAW file, 0.2% of the frame |
| Live view | 1056x704 JPEG, 22 to 27 frames per second. The first frame takes about 1.4 s |
| Magnified view | 1024x680 at 5x, a fifth of the frame each way. Asking for 10x returns the same picture |
| Magnified position | Top left corner of the area, in sensor pixels. The picture starts within about 15 pixels of it |
| Aspect ratio | 3:2, 4:3, 16:9 or 1:1. At any but 3:2, 5x stays inside the cropped picture, up to 0.17 of the frame away from the place asked for. The sensor size and the RAW file stay the same. A gphoto2 run that sets it takes no longer than one that reads it |
| Changing the view | No frames for about 0.5 s. The frame before that can still show the old view |
| After live view was off | 1x again. The camera still has the last position |
| Shutter | 30 s to 1/4000 in 1/3 stops, changed in under 50 ms during live view |
| ISO | Full stops, 100 to 12800 |
| Photo | About 25 MB, 1.7 to 1.9 s on MF including the transfer. 34 s at the slowest shutter, 30 s |
| JPEG | Making one from an 18 MP RAW file of about 25 MB takes about 1.1 s on the computer it was tried on |
| A photo during 5x | Live view stays on and goes back to 1x. coinbench sends the position and 5x again, and live view moves again after about 0.6 s |
| Repeatability | Ten photos of one scene differ by up to 0.09 stop, standard deviation 0.03, the whole frame together |

These affect the design:

- The browser enlarges the 5x frame to show 10x.
- 5x opens at the position the camera has. So coinbench sends the position first and then
  asks for 5x, every time.
- coinbench steps the shutter through the list the camera reports, and doesn't
  calculate speeds. The list uses rounded names such as `10.3` and `0.3`. coinbench reads
  the names as times only to rank them, to tell which are slower than 1 s, to find the one
  nearest to an adjusted shutter, and for the fake's photo. The rounding is at most 1/6 stop
  off true thirds, so an adjustment in thirds lands on the shutter that many places away.
  What it sends is always the camera's own name.
- With the lens on AF and libgphoto2 2.5.27, a photo takes about twice as long, 3.6 s
  against 1.9 s. By its source libgphoto2 then waits up to 2 s for a focus result. In two
  tries the focus didn't move. The camera reports its focus mode as `Manual` on MF and as
  `One Shot` on AF, so coinbench can tell.
- libgphoto2 copies a Canon's photo to the computer while it takes it, and by its source
  gives up after 90 s. So on the T3i a transfer that fails reads as a photo that failed.
- A photo with live view off leaves it off.
- Right after the cable is pulled, the first call fails without saying that the camera is
  gone. The next call says so. Not tried with a photo.
- The orientation tag in the RAW file can be wrong when the camera points straight
  down. coinbench ignores it.
- When a program was killed during live view, the camera stopped answering until its
  battery came out. So Ctrl-C always turns live view off and closes the camera first.
- After each of 7 stops of live view, the camera reported within a few milliseconds that it
  was off. libgphoto2 2.5.27 shows that only in its debug log.
- Once, right after connecting, the camera refused a change as busy (libgphoto2 error -110).
  It hasn't in 260 changes since, so nobody has measured how long that lasts.
- coinbench downloads photos from the camera's memory. The camera doesn't write them
  to its card.
- While the camera is plugged in over USB, its screen is off and its main dial is locked.
  So the exposure can only be changed from the computer.
- A lens without contacts has no aperture to choose from.

### Connecting

Linux desktops that use gvfs mount a camera when you plug it in. That blocks every
other program. If the camera is busy, coinbench:

1. Looks for a gvfs mount of this camera.
2. Unmounts it with `gio mount -u`. It never forces the unmount, so the photo being
   copied always finishes. Rarely, when you copy several, the unmount can land between
   two of them and stop the rest.
3. Tries to connect once more.

If gvfs refuses, or if some other program has the camera, the page says so.

Once coinbench has the camera, gvfs can't take it back. coinbench repeats these steps
each time it reconnects.

Each time it connects, coinbench also sets the camera to RAW, and leaves it on RAW. If the
camera can't be set to RAW, the page says so and coinbench keeps trying. For now
coinbench only works with Canon EOS cameras. On other makes libgphoto2 has other names for
the image format, the mode dial, where photos go and the focus mode.

coinbench also sets the camera's aspect ratio to the shape of the sensor, and leaves it so (see
Magnified live view). That only changes the camera's own JPEGs and its screen, not a RAW
file. If the ratio can't be set, coinbench connects anyway.

With more than one camera on USB, the page names them. coinbench connects once only one
is left.

### Exposure settings

coinbench reads the ISO, the shutter and the aperture from the camera, each with the values
that the camera offers. It leaves out what it can't work with, such as bulb and automatic
ISO. Each list comes in a fixed order: the ISO from low to high, the shutter from slow to
fast, the aperture from the lowest f-number to the highest.

With the mode dial off M the camera would choose some of them itself. So coinbench then
refuses to read or change them, and says that the dial is not on M.

### Magnified live view

Live view shows the whole frame or a part of it. The driver says how far the camera can
magnify. coinbench asks for a magnification, which can be a decimal such as 5.9, and for the
place that should be in the middle, in fractions of the frame. Near an edge the part is moved to stay inside the frame.

A Canon EOS keeps a magnified part inside the picture of its aspect ratio, which can be a
crop of the frame. So each time it connects, coinbench sets the aspect ratio to the choice
nearest the shape of the sensor, if one is within 1 percent of it. If the camera has no such
setting, no choice is near enough, or it refuses, 5x still works, but near an edge it can
show a part further in than coinbench says.

Live view shows the whole frame each time it comes on, so also after nobody was watching. It
can only be magnified while it is on.

The fractions keep each make's own way out of the rest of the code. Canon EOS cameras want
the top left corner in sensor pixels, so the driver needs the size of the sensor. The camera
reports it with its focus points when coinbench connects. libgphoto2 2.5.31 and older put it
in the setting `focusinfo`. Later versions leave it out there and only write it to their
debug log, so the driver also listens to that log while it connects and reads `focusinfo`.
If neither has the size, as with a libgphoto2 built without debugging, coinbench can't
magnify, and everything else works.

libgphoto2 doesn't say how far a Canon EOS magnifies or what live view shows. So the driver
assumes 1x and 5x, takes 5x to be a fifth of the frame each way, and keeps track of the view
itself.

### Photos

coinbench takes a photo, copies it from the camera's memory to the computer and removes it
from that memory. Nothing goes to the card. libgphoto2 remembers where photos go in
`~/.gphoto/settings`, which the `gphoto2` command uses too. If that file says the card when
coinbench starts, coinbench changes it to the camera's memory before the first photo. If a
photo lands on the card anyway, coinbench says where it is and leaves it there. It never
deletes anything from the card.

Before a photo coinbench checks that the mode dial is on M and that the camera is set to
RAW. Afterwards it compares what arrived with the size that the camera announced, and
refuses a photo that is not complete. On cameras where libgphoto2 takes and downloads the
photo in one step, that step does this check.

An error says whether taking the photo failed or downloading it. On those cameras a failed
download reads as a failed photo.

A photo takes as long as the shutter and the transfer. No live view frames come meanwhile,
and live view carries on afterwards. A camera can go back to the whole frame when it takes
a photo, so coinbench then magnifies live view again as it was. The session waits for a
photo that has started, also when coinbench is closing.

With the lens on autofocus the camera may refocus before the photo. coinbench still asks for
the photo and says with it that the lens was on autofocus. libgphoto2 may refuse the photo
when the camera reports no focus, and then the error says that the camera may not have found
focus.

### Session

libgphoto2 handles one operation at a time per camera. One goroutine owns the
camera, and nothing else calls the driver. It loops:

1. Run the next waiting command, if there is one.
2. Otherwise, if anyone is watching, get a live view frame and publish it.
3. Otherwise, wait.

Each viewer only ever gets the newest frame. A slow browser skips frames and
doesn't hold anyone up. Live view stops when nobody is watching, because it drains
the battery.

Live view also heats up the sensor. So a page with no mouse, keyboard or touch input for
10 minutes stops watching and shows a button that starts live view again. Each page counts
for itself: with several pages open, live view stays on until the last one pauses. The
server doesn't check for input.

A command that fails returns its error to the caller and live view carries on. If
the camera disconnects, waiting commands fail and the page shows it. The session
learns that the camera is gone when a frame or a command fails because of it. While
nobody is watching, it checks every 5 s whether the camera is still on USB. Whenever the
session has no camera, also at the start, it tries to connect at once. After each failed
try it waits longer: 1 s, 2 s, 4 s, then 5 s.

A photo is one command, and can take over 30 s at a slow shutter. Meanwhile no live view
frame comes, but the stream stays open, and the status still answers at once and says that
a capture runs. Other commands wait as usual. On Ctrl-C coinbench lets a photo that runs
finish and saves it before it closes the camera, for up to 2 minutes. A JPEG that is being
made from a saved photo gets the same time.

A camera can refuse a change because it is still doing something else. The driver then sends
it again after 100 ms, up to 5 times in all. The camera may have made the change all the
same, so this is only for changes that can be sent twice: the exposure, the image format, the
aspect ratio, where photos go and the magnification. Photos and reads are never repeated, and
a step that moves something a bit further must not be either. If the camera refuses to stop
live view while coinbench runs, the session asks again every 500 ms.

Closing a camera can leave its mirror up. So each time live view stops, the driver checks
that the camera reports it as off. What libgphoto2 says about its own setting isn't enough,
because that changes as soon as the camera accepts the stop.

- When nobody watches any more, the session stops live view again every 500 ms until the
  camera has reported it, up to 5 times. After that it waits for the camera to be closed, as a
  camera may have nothing to report when live view is off already. The page shows no error,
  and one that opens meanwhile gets live view at once.
  The driver only listens for the report during a try. So if something else reads from the
  camera between two tries, a late report can be lost, and closing then warns without need.
  If the camera stops answering after it accepted the stop, the session doesn't ask again and
  the page shows the reason.
- When the camera is closed with live view on, or without that report, the driver stops live
  view again until it comes, for about 2 s at most. Then the camera is closed in every case.
  Without the report coinbench says on the terminal that live view may still be on, asks you
  to switch the camera off and on, and exits with status 1.
- If live view never came on, for example because the first frame failed, one stop is enough.

libgphoto2 gives the report only in its debug log. If the log didn't show the setting while
connecting, the driver goes by the camera's answer to the stop.

A browser doesn't tell the page that a stream has ended. So the page gives each stream
an id and asks with the status whether it is still open. If not, it starts a new one,
unless it is paused.
The server ends a stream when a frame can't be written within 2 s, so a browser that
stopped reading doesn't keep live view on.

## Exposure and color

The background is the reference. It's in every photo, under the same light as the
coin.

All measurements use linear values from the RAW file, with the black level
subtracted. They're fractions of the range before clipping: 0 is black and 1 is
clipped. The camera has already processed its live view frames, so they're only good
for a rough estimate.

### What a profile stores

Each setup has its own profile. It's a JSON file in `coinbench/profiles` in your config
folder, which is normally `~/.config`.

```json
{
  "name": "20mm tube, infinity",
  "samplingRegion": {"x": 0.03, "y": 0.30, "w": 0.10, "h": 0.40},
  "target": 0.40,
  "jpegLevel": 0.80,
  "tint": {"r": 0.98, "b": 1.04},
  "reference": {"r": 0.61, "b": 0.59},
  "tolerance": 0.2,
  "iso": "100",
  "aperture": "8",
  "shutter": "1/13"
}
```

| Field | Meaning |
|---|---|
| `samplingRegion` | Where to measure the background, as fractions of the frame. The page outlines it on live view, whose frame can differ from the RAW file's by a few pixels |
| `target` | How bright the background should be in the RAW file (green) |
| `jpegLevel` | How bright it should be in the JPEG, in linear light |
| `tint` | The background's red and blue relative to the grey card. 1 is neutral |
| `reference` | The background's red/green and blue/green in the saved region, in the photo of the last saved measurement |
| `tolerance` | How close calibration has to get, from 0.2 to 1 stop |
| `iso`, `aperture`, `shutter` | Camera settings. Calibration updates the shutter. A save of a measured region can store the photo's (see "Measuring a sampling region") |

`target` and `jpegLevel` are separate: the background needs room below clipping in the RAW
file, and should still come out as bright as you want it in the JPEG. When coinbench fills in
`jpegLevel` from a photo, it takes the measured green times 1.62, at most 1. That is the gain
of a plain JPEG, so the profile's JPEG of that photo is as bright as the plain one. The page
warns while the target is less than one stop below clipping, which is above 0.5.

`jpegLevel` is how bright the sampling region comes out in every JPEG, whatever the
photo's exposure: the gain is `jpegLevel` over the region's measured green. Both numbers
were chosen for the place of the region, and the background is rarely even. So a new
sampling region carries `target` and `jpegLevel` over (see "Measuring a sampling region").

The values above are examples.

You can save a profile before it's finished. Zero means "not set yet" for the sampling
region, `target`, `jpegLevel`, `tint` and `reference`.

The file has the name of the profile. So a name can't be empty, contain slashes,
backslashes or `..`, end in a dot, or be longer than 250 bytes. If you edit a file by hand,
`name` has to match the file's name, and `tolerance` has to be there. coinbench refuses the
file when a field is misspelled or a value is out of range.

### Setting up a profile

1. With `None, plain JPEG` chosen, choose the ISO, the aperture and the shutter. Take plain
   photos and adjust the shutter until they look right. A profile without a target can't
   take photos yet.
2. Create the profile. It starts with these three settings.
3. Press `Set sampling region`, drag a rectangle over bare background or type its numbers,
   and press `Measure`. It takes a photo that is not kept, shows the values, and fills in
   `Target` and `Background brightness in the JPEG` from the photo. Check them, edit them if
   you want, and press `Save`. The profile can take photos then.
4. Put the grey card at coin height, with the background visible beside it.
5. Take a photo of the card. coinbench works out the tint from it.

If `Measure` says that the region is clipped, use a faster shutter and measure again. The
photo then has other settings than the profile. The checkbox `Also save this photo's
settings in the profile` is ticked at first for a profile without a target, so `Save` stores
the photo's settings with the target, and they belong together.

The measured line shows three decimals, which is enough when you type a target from it.
`Use this photo's green` puts it in the field with four.

coinbench accepts a sampling region that gets gradually brighter or darker. It refuses
one with a shadow, a coin edge or clipped pixels in it, as far as it can tell (see
"Measuring a sampling region").

Steps 5 and 6 are optional, but a white background usually isn't neutral. Many papers
have brighteners that make them slightly blue, and treating that as neutral turns the
coin yellow. If you skip the grey card, coinbench assumes the background is neutral, and
the page says so.

```
tint.r = (background.r / background.g) / (card.r / card.g)
tint.b = (background.b / background.g) / (card.b / card.g)
```

### Measuring a sampling region

A new sampling region is set in two steps. A measurement takes a photo that is not kept,
measures the rectangle in the RAW file and gives the values and what a save would change.
It saves nothing. A save then writes the rectangle to the profile. So a rectangle that was
drawn wrong never replaces the old one at once. The page does it in the box "Profile". The
two requests are in "Web interface".

A measurement refuses a region, in this order, when it is:

1. Under 2% of the frame either way. This is checked before the photo.
2. Too small for the camera's photos. The region is split into 8 by 8 tiles, and each
   tile needs at least 16 green pixels.
3. Clipped: a pixel is at the limit. Use a faster shutter or move the region.
4. Too dark: a color is more than 10 stops below clipping. These two are the rules that a
   photo's JPEG has.
5. Not even. coinbench averages the green of each tile and fits a flat, tilted plane
   through the 64 averages. The region is refused when a tile is more than 0.1 stop from
   the plane, or when parts of it are near black.

Light that changes in a straight line lies on the plane and passes however steep it is.
Light that falls off in a curve leaves a little, typically a few hundredths of a stop. A
coin's rim or a sheet's corner moves a few tiles far more.

What this doesn't catch:

- A small thing at the edge of the region counts nearly in full, but a straight edge
  through its middle is partly taken up by the plane. A step of up to about a quarter stop
  there can pass.
- The edge of a soft shadow often passes.
- A region that lies wholly on a coin or wholly in an even shadow.

So look at the outline and the numbers before you save.

When the profile already has a sampling region and a target or a JPEG level, the same
photo measures the old region too, with the same checks except the 2%. Both numbers are
multiplied by the new region's green over the old one's and rounded to four decimals, so
photos stay as bright as before. A number that is 0 is not carried over. The measurement is
refused, and says what helps, when:

- The old region fails a check. Change the shutter if it is clipped or too dark, take away
  what lies in it if it is not even. One that is too small for the camera's photos can't be
  checked.
- The JPEG level would go over 1, or the target reach 1. Choose a darker place, or lower
  the number in the file first.
- A number above 0 would round to 0, which means "not set". Choose a brighter place.

When none of that helps, write the new region into the profile's file by hand.

Measure under the profile's own light: the carry-over trusts one photo for the ratio
between the two places. It keeps the brightness, not exactly the color. The white balance
is measured in the region too, so a light whose color differs between the two places
changes the coin's color a little.

A measurement that passes also says what the target and the JPEG level start with: the
profile's own, or the carried ones. One that is still 0 is taken from the photo: the target
is the region's green, and the JPEG level the green times 1.62, at most 1, both rounded to
four decimals. A profile with one of the two gets the other from the photo.

A save writes the region, the target and the JPEG level that it is sent, and `reference`
from the measured region. So a profile can take photos after every save: a save that would
leave it unable to, such as with a target of 0, is refused. It writes only the measurement
that coinbench keeps, and only while the profile's file has the same values as when it was
measured. Otherwise it asks you to measure again.

When the photo had other settings than the profile, the save can also store the photo's
ISO, shutter and aperture, for any profile. It stores those that differ, by the rules of
creating a profile, and only all or none of them: nothing when a setting couldn't be read,
or when the camera has a value that it doesn't offer, such as bulb or the aperture of a lens
without contacts on a profile that has an aperture.

### Calibrating

Calibrate when the light or the camera has moved. coinbench then repeats these steps:

1. Take a photo and measure the sampling region.
2. Work out `error = log2(target / green)`, in stops.
3. Stop if the error is within tolerance.
4. Move the shutter to the value in the camera's list that is nearest to the time the error
   asks for, and at least one place.

If the sampling region is clipped, coinbench can't measure it. It makes the shutter one stop
faster and tries again.

coinbench doesn't change the ISO or the aperture. The tolerance defaults to 0.2 stop and
can't go lower. A tolerance of 0.2 means up to 0.2 stop too dark or too bright. The shutter
only has the camera's values, so some error always stays, and photos vary a little on top
of that. So at 0.2 one more photo can be needed, and a camera with steps of 1/2 stop may not
settle at all.

Calibration never uses a shutter slower than 1 s. If the background needs more, it tries 1 s
and then fails with "the light is too dim". The answer is more light, a wider aperture or a
higher ISO, since coinbench doesn't change those two. If the shutter is slower than 1 s when
calibration starts, it starts at 1 s.

Calibration fails when:

- it has taken 10 photos, which takes about a minute. The message says how close it got.
- the sampling region is still too bright at the camera's fastest shutter.
- the light is too dim, as above.
- the sampling region is too dark to measure: one of its colors is more than 10 stops below
  clipping. The message names that color. A lens cap, a light that is off or a shutter far
  too fast can do that. At 1 s it needs more light.
- it is cancelled. It stops after the photo that is being taken, even if that photo settles.

The shutter then goes back to what it was, and the message says if that failed. The profile
stays as it was.

coinbench can use live view for a rough first guess, because its brightness follows the
shutter. That saves photos but isn't required.

### Correcting each photo

`measured` is the sampling region's red, green and blue in that photo. `adjust` is the per-coin
adjustment in stops, normally 0.

```
red   = tint.r * measured.g / measured.r
green = 1
blue  = tint.b * measured.g / measured.b

error = log2(target * 2^adjust / measured.g)
gain  = (jpegLevel / target) * 2^error
```

The gain brightens the RAW data to the JPEG level, and corrects the small error that the
shutter steps leave. The error is counted from the target moved by the adjustment, so the JPEG
keeps an adjustment and doesn't correct it away. coinbench turns off LibRaw's automatic
brightness, since it would treat each photo differently. The page shows `error` and warns when
it's large, because that usually means something moved. Large is more than 0.1 stop beyond the
profile's tolerance, since photos vary a little and a calibration can end right at the
tolerance.

### Very bright or dark coins

A shiny coin can clip even when the background is right, and nothing can fix that later.
Use the per-coin adjustment for these, `Adjustment` in the box "Photo". It moves the profile's
shutter by up to 3 stops either way, in 1/3 stops, and the correction above keeps the change.
It moves the shutter for the photo only: coinbench sets it, takes the photo and puts the
camera's shutter back, in one go. Live view doesn't show the adjustment, so judge it from the
JPEG. The adjustment is counted from the profile's shutter, not from the one the camera has,
since the target belongs to the profile. It goes back to `None` when the coin id changes, so
both sides of a coin match.

coinbench uses the camera's shutter that is nearest to the profile's moved by the adjustment.
On a camera with half stops, 1/3 and 2/3 stop land on the same half stop, and the correction
makes up the rest. The photo record holds the adjustment that was asked for. An adjustment
that needs a shutter slower than 1 s is taken. When a brighter one needs it, the note below the
box says so, such as `the adjustment needed a 2 s shutter`. That is not the note for a slow
shutter on the camera, which means too little light: an adjustment is slow on purpose.

The background gets lighter or darker with it, but its color doesn't change. With
`jpegLevel` at 0.80, the background in the JPEG is (out of 255):

| Adjustment | Background |
|---|---|
| 0 | 231 |
| -1 stop | 170 |
| -2 stops | 124 |
| -3 stops | 89 |

If a brighter adjustment clips the background, coinbench can't measure that photo. A white
background leaves room for about 1 stop brighter. Then coinbench:

- uses the color saved with the profile, `reference`, for the white balance:
  `red = tint.r / reference.r` and `blue = tint.b / reference.b`
- assumes `error` is 0
- warns that the JPEG has the saved color and that its brightness could not be checked

The clipped background comes out white, and the saved color sets the white balance of the
coin. That color is right only while the light's color is what it was when it was saved, so
measure and save the sampling region again after the light changes. A clipped background with
no adjustment or a darker one gets no JPEG, only a warning, and the RAW file is kept: nothing
asked for a brighter photo, so the light or the setup is wrong.

These are refused before the photo, with the reason:

- a brighter adjustment with a profile that has no saved color yet. Measure the sampling
  region and save it once for that profile
- an adjustment with a profile whose shutter is missing or not a time, such as bulb
- an adjustment while the camera's shutter is not one of its choices, such as bulb, since
  coinbench could not put it back. Choose a shutter, or set the adjustment to `None`
- an adjustment that needs a shutter past either end of the camera's list

### Checking highlights

For shiny coins, coinbench can suggest the adjustment. When you press "Check highlights",
it repeats these steps, starting from the current adjustment:

1. Take a photo and count the clipped pixels in the whole frame.
2. Stop if there are few enough. Small glints on metal are normal, so the limit isn't 0.
3. Make the adjustment one stop darker.

It stops at -3 stops, and says so if the coin still clips there. You can accept the
suggestion, change it or ignore it. coinbench doesn't keep these photos.

This doesn't need to know where the coin is, because the background shouldn't clip. If
the background clips, coinbench asks you to calibrate first.

There's no equivalent for dark coins. Set those by hand.

## Taking a photo

When you press capture, coinbench:

1. Checks the coin id, the side and the profile, that it can save in the folder, and that
   the photo isn't there yet. That is any file named `<id>-<side>` plus one ending, such as
   `123-obverse.cr2` or `123-obverse.jpg`. It reports any problem before it takes the photo.
2. With a profile, reads which of the camera's ISO, shutter and aperture differ from the
   profile's. Without an adjustment it changes none of them. With one it first sets the
   adjusted shutter, so the shutter never differs. Then it takes the photo and downloads the
   RAW file. After an adjusted photo it puts the shutter back to what the camera had, also
   when the photo failed. If that fails, the photo is still saved and the page says why.
3. Saves the RAW file.
4. Measures the sampling region, then corrects and renders the photo.
5. Saves the JPEG next to the RAW file, and with a profile the photo record too.

If anything fails after step 3, coinbench keeps the RAW file and says why there is no JPEG.
Without a JPEG there is no photo record either. If only the photo record can't be saved,
coinbench keeps the JPEG too, and the page says why there is no record.

Without a profile, the JPEG is plain: coinbench measures and corrects nothing, and there is
no photo record. The white balance is the one that the camera stored in the RAW file, and
every plain JPEG is made 0.7 stop brighter, about as bright as the camera's own. That costs
the detail in the brightest parts, which a profile or the RAW file keeps. If the file has no
white balance that can be used, the colors are the sensor's, and the page warns.

When a photo replaces another, coinbench removes the old photo record and the old JPEG
before it makes the new ones. So they never belong to another photo than the RAW file beside
them, even if the new JPEG fails. If one of the two can't be removed, such as a folder of
that name, there is no new JPEG, and the page says why.

coinbench names the files `<id>-obverse` and `<id>-reverse`, ending in the camera's own,
such as `.cr2`, and in `.jpg`. They go to the folder that `-out` names, by default `photos`
in the folder that coinbench was started in. coinbench makes the folder with the first
photo.
It writes to a temporary file and then renames it, so an interrupted save doesn't leave
half a photo. The photo record has the same name, ending in `.json`.

Spaces around the coin id are dropped. It can't be empty or contain path separators or
`..`, and the name without its ending can be 240 bytes at most. You have to
confirm before coinbench replaces an existing photo: the page asks, with the file's name
and the profile, and replaces it only with `Replace it`.

### Making a JPEG later

You can make a JPEG from any saved RAW file, with or without a camera connected. Use it
to correct a photo that was taken without a profile, in place of its plain JPEG, or to change
the brightness without taking the photo again.

The photo record holds a copy of the profile and the per-coin adjustment used for that
photo:

```json
{
  "profile": {"name": "20mm tube, infinity", "target": 0.40, "jpegLevel": 0.80},
  "adjust": 0
}
```

The real record has every profile field. It's a copy, so calibrating or editing the profile
later doesn't change old photos. Its `iso`, `aperture` and `shutter` are the profile's too.
The photo's own can differ, and are in the RAW file. Without the adjustment, coinbench would
treat a photo that was made darker on purpose as a mistake and correct it. A JPEG made later
keeps the adjustment in the record, whichever profile it is made with. A photo with a brighter
adjustment and a clipped background gets the saved color of the profile it is made with, as
under "Very bright or dark coins", and no JPEG if that profile has none.

To make a JPEG, choose the photo in the box "Saved photos" on the page, keep
`As in the photo record` or choose a saved profile, and press `Make JPEG`. If there's no
record, you have to choose a profile. It has to match the setup the photo was taken with. The
JPEG brightness can be changed for this JPEG only. coinbench asks before it replaces a JPEG or
a photo record. Other programs can use `POST /api/jpegs`, described under "Web interface".

A saved profile is used as it is now. If its sampling region has moved since the photo was
taken, the new place is measured in the old photo, which is right only if that place is bare
background in the old photo too. coinbench can't check that. A photo record keeps the region
that its JPEG was made with.

coinbench then writes a new photo record, with the profile and the brightness that the JPEG
was made with. It never changes the RAW file or the saved profile.

## Web interface

The page has live view, exposure controls, magnification, profile, coin id, side,
per-coin adjustment and a capture button. It also lists saved photos, for making JPEGs
later. Next to the magnified view is a number that rises as the picture gets
sharper, and the best value so far. To focus, move the camera until the number peaks.

| Endpoint | Does |
|---|---|
| `GET /api/status` | Camera, what's running, whether the page's stream is open. Battery and warnings are planned |
| `GET /live.mjpg` | Live view as MJPEG |
| `GET`, `PUT /api/settings` | Exposure settings and the allowed choices |
| `GET`, `PUT /api/magnification` | What live view shows, and changing it |
| `GET /api/sharpness` | How sharp the newest frame of the page's stream is |
| `POST /api/captures` | Take a photo |
| `POST`, `DELETE /api/highlights` | Start or cancel a highlight check |
| `GET /api/photos` | List saved photos |
| `POST /api/jpegs` | Make a JPEG from a saved RAW file |
| `GET /api/profiles` | List the profiles with their camera settings, sampling regions, targets and JPEG levels |
| `POST /api/profiles` | Make a profile with the camera's settings |
| `DELETE /api/profiles/{name}` | Delete a profile |
| `POST /api/profiles/{name}/measurements` | Measure a new sampling region in a photo that is not kept |
| `PUT /api/profiles/{name}/region` | Save a measured sampling region, a target and a JPEG level in the profile |
| `POST`, `DELETE /api/calibration` | Start or cancel calibration |

The details will settle as each part is built. Bad input returns 400. Anything that
would overwrite a file or profile returns 409, and so does a capture, a measurement or a
JPEG while one of them is running. A start while a calibration is running will too.

`GET /api/status` has `"running": "capture"` while a photo is taken, also one for a
measurement, `"running": "jpeg"` while a JPEG is made from a saved photo, and no `running`
otherwise.

`GET /api/profiles` answers
`{"profiles": [{"name": "20mm tube, infinity", "iso": "100", "aperture": "8", "shutter": "1/60", "samplingRegion": {"x": 0.03, "y": 0.3, "w": 0.1, "h": 0.4}, "target": 0.4, "jpegLevel": 0.648}]}`,
sorted by name. A setting, a region, a target or a JPEG level that the profile doesn't have
is left out. A broken
profile has its name and the reason, such as `{"name": "side", "error": "side.json: ..."}`.
It asks the camera nothing. A folder that can't be read is 500 with the reason. coinbench
starts also when it can't work out where that folder is. It then prints why, and everything
that needs a profile is 500 with that reason.

`POST /api/profiles` takes `{"name": "20mm tube, infinity"}`, drops spaces around the name,
and saves a profile with the camera's ISO, shutter and aperture and the smallest tolerance.
The rest is not set, so photos can't be taken with it yet. It answers 201 with the name and
the settings, as in the list. The aperture of a lens without contacts is not saved. Any other
value that the camera doesn't offer, such as bulb or automatic ISO, is 409 with the setting
and the value in the reason, since the camera could never be set to it. A name that exists is
409 too, and so is the mode dial off M. A bad name is 400. Without a camera, or with one that
is busy or not ready, it's 503. Nothing is saved then.

`DELETE /api/profiles/{name}` answers 204. A profile that isn't there is 404, a bad name 400,
and a file that can't be removed 500. It doesn't need a camera or open the file, so a broken
profile can be deleted.

`POST /api/profiles/{name}/measurements` takes `{"x": 0.01, "y": 0.02, "w": 0.12, "h": 0.2}`,
a region in fractions of the frame. The four numbers are rounded to four decimals first,
and the rounded region is the one that is measured and saved. It needs no target, so a
profile made on the page can be measured. Before the photo: no profile folder is 500, a bad
name 400, a profile that isn't there 404, a broken one 400 and a file that can't be read 500.
A region that isn't four numbers, is outside the frame or is under 2% of the frame either
way is 400. Then it takes a photo with the camera's settings as they are, as a capture
does, with the same answers: 409 with `running` while a job runs, 503 without a camera or
when coinbench is stopping, 409 off M, and 500 when the photo fails or is no RAW file. The
photo is measured and dropped. Nothing is written, neither the profile nor a photo.

A region that passes is 200 with
`{"measurement": "<id>", "region": {"x": 0.01, "y": 0.02, "w": 0.12, "h": 0.2}, "red": 0.213, "green": 0.402, "blue": 0.297, "uneven": 0.03}`,
with `uneven` in stops, and `af` and `differs` as in a capture's answer. When a target and a
JPEG level are carried over, it also has
`"carryOver": {"stops": -0.19, "oldTarget": 0.31, "target": 0.272, "oldJPEGLevel": 0.45, "jpegLevel": 0.395}`,
where `stops` is how much brighter the new place is than the old one. It is left out when
the rounded numbers are what the old ones round to, or when the region rounds to the old
one. It also has what the page's fields start with, as `"target": 0.4, "jpegLevel": 0.648`,
with `"fromPhoto": ["target", "jpegLevel"]` naming those that are from the photo, left out
when none is. `"canSaveSettings": true` says that the photo's settings differ from the
profile's and can be stored in it, and is left out otherwise. A refused region is 200 too,
with `refused` and the reason, the region, and the values that were measured, but no
`measurement` and none of these four.

coinbench keeps only the newest measurement that passed, in memory, with a random id. A
newer one from any page, for any profile, replaces it, and a restart forgets it.

`PUT /api/profiles/{name}/region` takes
`{"measurement": "<id>", "target": 0.4, "jpegLevel": 0.648, "saveSettings": false}`. It
saves the kept measurement's region and reference with the two numbers as they were sent,
and with `saveSettings` true also the photo's settings that differ. It leaves the other
fields as they are. It answers 200 with
`{"region": {"x": 0.01, "y": 0.02, "w": 0.12, "h": 0.2}, "target": 0.4, "jpegLevel": 0.648}`.
Then the measurement is forgotten, so a second save of it is refused. No id is 400, and so
is a missing or `null` number, and one that isn't a number. An id that isn't the kept one,
or belongs to another profile, is 409 and says to measure again. So is a profile whose file
has other values than when it was measured. A profile that was deleted since is 404, a
broken one 400, and a file that can't be read or saved 500. A profile that couldn't take
photos with the two numbers is 400 with the reason, such as a target of 0, below 0 or of 1
or more, or a JPEG level of 0, below 0 or above 1. So is `saveSettings` for a measurement
without `canSaveSettings`. After a 400 for a number or the settings, the measurement is still
kept. The file is as before after each of these. It needs no camera and runs during a
photo.

`POST /api/captures` takes
`{"id": "123", "side": "obverse", "profile": "20mm tube, infinity", "adjust": -1, "replace": false}`,
where `profile`, `adjust` and `replace` can be left out. `adjust` is the per-coin adjustment in
stops, any number from -3 to 3, over 0 for brighter. Another number than 0 needs a profile.
It answers when the JPEG is saved too, or has failed, with 201 and
`{"file": "123-obverse.cr2", "folder": "/home/me/photos", "jpeg": "123-obverse.jpg"}`, and
`"af": true` when the lens was on AF. With a profile the answer also has:

- `profile`, its name
- `differs`, the settings that the photo had and the profile has otherwise, such as
  `[{"setting": "shutter", "camera": "1/30", "profile": "1/60"}]`. A setting that the profile
  doesn't have is never in it. It's left out when nothing differs. When a setting can't be
  read, that one and those after it, in the order ISO, shutter, aperture, aren't compared,
  and the photo is taken anyway
- `exposureError`, in stops, over 0 when the photo is too dark. It's left out when the
  background could not be measured
- `"large": true` when that error is large
- `"clipped": true` when the sampling region is clipped. With `jpeg` too, the JPEG was made
  with the saved color, and there is no `exposureError`
- `adjust`, the adjustment, left out at 0
- `shutter`, the shutter that an adjusted photo was taken at, and `"slow": true` when a
  brighter adjustment needed one slower than 1 s
- `shutterError`, why the shutter is not back at what it was after an adjusted photo

Without a profile it has `whiteBalance`: `camera`, or `none` when the RAW file has none that
can be used. If there is no JPEG, the answer is still 201, since the photo is saved, without
`jpeg` and with the reason in `jpegError`. If there is a corrected JPEG but its photo record
could not be saved, the reason is in `recordError`.

It checks everything it can before the photo. A bad id or side is 400, and so is a profile that
doesn't exist, is broken, or has no target or sampling region yet. So is an adjustment outside
-3 to 3, one without a profile, one with a profile whose shutter is missing or not a time, a
brighter one with a profile without a saved color, and one that needs a shutter past either end
of the camera's list. All of these but the last come before the question about a photo that is
there already. An adjustment while the camera's shutter is not one of its choices, such as
bulb, is 409. A profile's file that can't be read is 500. Another capture that runs is 409 at
once, with `"running": "capture"` in the answer. No camera, or a camera that stays busy for 3 s
or isn't ready, is 503. A folder that can't be made or written is 500. A photo that is there
already is 409 with `"exists": "123-obverse.cr2"` in the answer, and `replace` replaces it. The
mode dial off M is 409. If the photo fails it's 500 with the driver's reason, and if it was
taken but not saved, 500 with `the photo was taken but not saved as` and the reason. A photo
that has started is saved even when the browser leaves. A capture that waits for its turn while
coinbench stops is 503 and never taken.

A saved photo is a regular file in the output folder named `<id>-obverse` or
`<id>-reverse`, a dot, and any ending but `jpg`, `jpeg` or `json` in any case. So it works
for any camera's RAW files. Folders, links and coinbench's temporary files are not photos,
and nor is a name that a coin id couldn't give, such as one with `..`. A photo's JPEG is
exactly `<name>.jpg` and its record `<name>.json`. A file such as `123-obverse.JPG` is left
alone.

`GET /api/photos` answers 200 with the folder and its saved photos, sorted by name, such as
`{"folder": "/home/me/photos", "photos": [{"file": "123-obverse.cr2", "jpeg": true, "profile": "side", "jpegLevel": 0.45}]}`.
`jpeg` is there when something is named like the photo's JPEG. `profile` and `jpegLevel` are
from the photo record, and left out without one. A record that can't be loaded gives the
reason in `recordError`. When two photos share a name, such as `123-obverse.cr2` and
`123-obverse.png`, each has the other in `sameName`. A folder that isn't there yet gives an
empty list, and one that can't be read is 500 with the reason. It needs no camera and opens
no photo.

`POST /api/jpegs` takes
`{"file": "123-obverse.cr2", "profile": "side", "jpegLevel": 0.5, "replace": false}`, where
only `file` is needed. It makes the photo's JPEG and photo record, and needs no camera.

- With `profile`, the saved profile of that name is used as it is now. Without it, the copy
  in the photo record is used. A photo without a record needs a profile.
- `jpegLevel`, above 0 and at most 1, replaces the profile's for this JPEG and its record.
  The saved profile is never written.
- The adjustment comes from the photo record, if it can be loaded, and is 0 otherwise.

It answers 201 with
`{"file": "123-obverse.cr2", "jpeg": "123-obverse.jpg", "folder": "/home/me/photos", "profile": "side", "jpegLevel": 0.5, "exposureError": 0.1}`,
`"large": true` when the error is large, `"clipped": true` when the JPEG was made with the
saved color, with an `exposureError` of 0, and the reason in `recordError` when the JPEG was
saved but its record wasn't.

A bad request, file name, profile or `jpegLevel` is 400, and so is a photo without a record
and without a profile, or with a record that can't be loaded or has no target or sampling
region yet. A name that isn't one of the saved photos is 404, so a name can never reach
outside the folder. A running capture or JPEG is 409 with `running`. Without `replace`, an
existing JPEG is 409 with `"exists": "123-obverse.jpg"`, and a photo record without its JPEG
is 409 with `"exists": "123-obverse.json"`. Two photos with one name are 409 with the reason
and `sameName`, and get no JPEG until one is moved away, since they would share one JPEG and
one record. A photo that can't be made into a JPEG with that profile and adjustment is 422
with the reason, and `clipped` or `exposureError` when they are known. A folder, photo or
profile file that can't be read, and a file that can't be removed or saved, are 500.

The new JPEG is made before anything in the folder changes, so after a 400, 404, 409 or 422
the old JPEG and record are as they were. Then the old record is removed, the JPEG saved
and the new record saved, so a record is never beside another JPEG than its own. If the
JPEG can't be saved, the old record is written back, and the answer says what is still
there.

The exposure controls are a dropdown each for the ISO, the shutter and the aperture, with the
camera's own names for the values. Two buttons beside each go to the next darker or brighter
value in its list. The page has no values or steps of its own: it works from the lists that
the camera reports, whatever is in them. `GET /api/settings` returns each value and its
choices. `PUT /api/settings` takes one change, such as
`{"setting": "shutter", "value": "1/60"}`. A setting or a value that the camera doesn't have
returns 400, and the mode dial off M returns 409. Without a camera it's 503, also when the
camera is busy with something else for more than 3 s. If the camera still isn't ready after
the driver's tries, it's 503 too, with a reason that says to try again, and the page keeps
its controls. The shutter's part of
`GET /api/settings` also has `slow`, the choices that are slower than 1 s, such as
`"slow": ["30", "25"]`. It's left out when there are none, and a name that doesn't read as a
time is never in it.

A page that shows live view reads the settings again every second. That is how it notices
that the mode dial was turned, that another page changed a value, or that another lens or
camera brought other choices. A paused page doesn't ask the camera for anything, and no page
reads the settings or the view while a photo is taken. The page shows each step at once, but
sends a dropdown's value only once it has stayed for a quarter of a second. So a held arrow
key or fast clicks send one change, and live view goes on. If the camera refuses a change,
the page says why and goes back to what the camera has. A value that can't be chosen, such
as bulb, is shown until you choose another.

In a wide window the controls are in a column on the left, and the picture beside them is as
large as fits the window's height at 3:2. A picture of another shape can need scrolling. In a
window narrower than 70rem, 1120 pixels at the usual text size, the picture is below the
controls.

The box "Magnification" has a button for each magnification: the whole frame, each one that the
camera offers, and one more at twice the camera's highest. That last one is the page's
own. It asks the camera for its highest and shows the picture at twice the size, cut to
the same box. A click on the picture puts that spot in the middle, magnified, and a click
on the magnified picture moves there. While a sampling region is being selected a click
does neither. Near an edge of the frame the camera keeps its part
inside the frame.

`GET /api/magnification` returns what live view shows and what the camera offers, such as
`{"zoom": 5, "part": {"x": 0.4, "y": 0.4, "w": 0.2, "h": 0.2}, "choices": [1, 5]}`. The
part is in fractions of the frame. `PUT /api/magnification` takes
`{"zoom": 5, "x": 0.5, "y": 0.5}`, the place for the middle, and returns the same as `GET`.
A magnification that the camera doesn't have and a missing field return 400. Above 1x, a
place outside the frame returns 400, and with live view off it's 409. Without a camera or
with one that is busy or not ready it's 503. If the camera refuses, it's 500 with the driver's reason. A
camera that coinbench can't magnify answers 400 with the reason.

The page works in fractions of the frame and knows no sensor size. It reads the view once
a second with the settings. That is how it follows another page and live view
that was off. The doubling belongs to each page: another page shows the camera's picture
as it is. Once a page has read the view, its buttons don't move the camera away from where
another page has put it. Before that read, they can move it back to where this page last
had it. The picture has the same width at every magnification, whatever size the camera's
frames have.

The sharpness number is the mean square of the Laplacian of the frame's grey picture: higher
is sharper. It only compares within one view of one scene, not across coins, lights or
exposures. The page asks for it about three times a second and shows the mean of the last
three new frames, with the highest such mean as `best`. The best starts over when the page
opens a new stream, when the view or the magnification changes, also between the camera's
highest level and the page's doubled one, when the shown half moves at the doubled level,
when the camera has taken a new ISO, shutter or aperture, and with the button `Reset best`.
After a change of the view or the exposure the page ignores every frame of the next second,
since the camera can still send one of the old view. A photo does not start the best over,
but no frame counts during it or in the second after it, for the same reason. If three
answers in a row bring no new frame, as during a photo, the line says `not read` and keeps
the best until frames come again. The number is not announced by itself: a screen reader
user reads the line when they want it. With the checkbox `Read sharpness aloud` ticked, a
screen reader reads the line every few seconds while it changes. A change smaller than one
step of the last digit isn't read, so a steady picture stays quiet, and neither is `not
read` in the second after a change. `Reset best` and the checkbox ask the camera for
nothing, so they stay usable during a photo. Nothing is read aloud during a photo or in the
second after it.

`GET /api/sharpness?stream=ID` answers `{"sharpness": 41.2, "frame": 812}`, the score of
the newest frame of that stream and the frame's number in it, from 1. The same `frame`
twice means that no new frame came. With `x`, `y`, `w` and `h`, in fractions of the frame
with `x` and `y` its top left corner, it scores only that part. The page sends them only at
its doubled level, for the half that the picture shows. Some but not all of the four, one
that is not a number, or a part outside the frame or under 3 pixels returns 400. A stream
that isn't open or has had no frame yet returns 404, and a frame that can't be read 500. It
never asks the camera, so it answers at once while the camera is busy.

The box "Profile", below the magnification, has a dropdown with the profiles that starts with
`None, plain JPEG`. While coinbench answers, the page reads the profiles every second, also
without a camera, on a paused page and during a photo, so an edit of a profile's file shows
within about a second. Only the names in the dropdowns are from the first list that could be
read. If the profiles can't be read, the page keeps what it last read, and photos without a
profile still work. The line below the box then says why, once, also after another choice, and
is emptied when they can be read again.

While a profile is chosen, a line in the box says what its file has: `Sampling region: left 3%,
top 30%, width 10%, height 40% of the frame.`, `No sampling region yet.`, or `This profile can't
be used: ` and the reason, also when its file is gone. While the profiles can't be read it says
that instead. A second line says what the file has as its target and JPEG brightness:
`Target 0.31, JPEG brightness 0.45.`, `No target yet. Measure a sampling region to set one.`,
or which one of the two is missing. It is hidden while the first line says that the profile
can't be used. The picture outlines the region with a light line between two dark ones, in the
part of the frame that it shows, also when magnified. A screen reader skips the outline, and a
click goes through it to the picture. There is no outline before the camera has said what live
view shows, and none of the saved region while the profiles can't be read. After a change of
the view the old picture stays for about half a second while the outline has already moved,
and the first frames after a photo at 5x can be of the whole frame.

`Set sampling region`, below that line, starts selecting a new region for the chosen profile.
It shows the group "Sampling region": four fields, `Left`, `Top`, `Width` and `Height` in
percent of the frame with one decimal, filled with the profile's region if it has one, then
`Measure` and `Cancel`. A drag on the picture sets the fields, also on a magnified picture,
and stops at the picture's edge. While selecting, the outline shows the fields with a dashed
line, the cursor on the picture is a crosshair, and the line in the box still says what the
file has. On a touch screen a drag on the picture then draws and doesn't scroll the page.
`Take photo` uses the saved region, not the draft.

`Measure` first sends the changes of the exposure that wait, as a photo does, and then
measures the fields as "Measuring a sampling region" says. The line below the box says
`Measuring the background`, then what was found or why it was refused. A measurement that
passed shows its values, where the numbers in the fields come from (the photo, a carry-over or
the profile), AF as a photo's note does, and what `Save` writes. Nothing is saved yet. Below
that are two number fields, `Target`, from 0.0001 to 0.9999, and `Background brightness in
the JPEG`, from 0.0001 to 1, filled in as "Measuring a sampling region" says, and a hint about
them. The arrow keys leave the two numbers as they are, and the fields have no small arrows: a
step of 1 would put either number at the edge of its range. `Use this photo's green` puts the
measured green in `Target` and moves the focus there. The line beside the button gives that
green and the settings of the photo that differ from the profile's, and a screen reader reads
it with the checkbox and `Save` too. While the photo's settings differ and can be stored, the
checkbox `Also save this photo's settings in the profile` shows, ticked at first for a profile
without a target and unticked for one with a target. While it is ticked and `Target` holds
another number than the photo's green, a line says so, and that `Use this photo's green`
makes it match the settings. A warning shows while `Target` holds a
number above 0.5, and the line below the box repeats it after a `Measure` that fills one in.
It never refuses a save.

Typing in the two fields keeps the measurement. A change of the rectangle, by a drag or by
typing, drops it and the typed numbers, so `Save` always saves what the fields show. A photo
doesn't. `Save` first lets the browser check both fields. If one is empty, not a number or
out of range, the browser says why at the field and moves the focus there, the line below the
box says `Not saved: `, the field's name and the browser's reason, and nothing is sent.
Otherwise `Save` writes the region, the two numbers and the background's color to the profile
and ends selecting. The line below the box names the two numbers, and then either that the
profile now uses the photo's settings, or, when it keeps its own, which settings the photo had,
and the warning if the target is above 0.5. If coinbench refuses it, such as after an edit of
the file or a newer measurement from any page, the line says why, and you measure again.

A small drag is most likely a click with a shaky hand. A press on the picture that never gets
5 pixels from where it started changes nothing. After a measurement that passed, a larger
drag of less than 2% of the frame either way, the smallest region that coinbench measures,
first asks `Replace the measured region?`, with the focus on `Keep`. `Replace` puts the drag
in the fields and drops the measurement. `Keep`, Escape and a new press on the picture leave the
fields and the measurement as they were. The question closes with the measurement, such as on
`Measure` or when selecting ends.

A drag draws only while the picture is magnified 8 times or less, counting the page's own
enlargement. More, and the smallest region fills much of the picture, so while selecting a
line of its own under the hint says to zoom out, and a press there says it again. It is
not the line below the box, so the notes of `Measure` and `Save` stay. The line empties when
the magnification is low enough again or selecting ends. The numbers can be typed at any
magnification.

`Cancel`, Escape, another profile and `Delete profile` end selecting and save nothing. An
Escape on a dropdown or during typing in another script ends nothing. A broken profile
doesn't start it, and the line below the box says why. A file that breaks while selecting
leaves the fields as they are. While the page measures, nothing can change what it asked: the
group, the dropdown and `Delete profile` are disabled too, and Escape and a drag do nothing,
also a drag that went on when `Measure` was pressed. After `Measure` the focus is on it
again, so a second Enter measures again and never saves. The Tab key goes on to `Target`,
`Use this photo's green`, `Background brightness in the JPEG`, the checkbox if it shows, and
`Save`. Enter in a field saves nothing.

Choosing a profile sets the camera's ISO, shutter and aperture to the profile's, as if you had
chosen them in their dropdowns. A setting that the profile doesn't have stays as it is. `None`
changes nothing, and neither does a choice during a photo or while the settings can't be read.
After that the page only compares. While a dropdown shows another value than the profile's,
whatever the reason, a note below `Take photo` says so, such as `Shutter is 1/30, but macro
uses 1/60.`, and whether the camera doesn't offer the profile's value. The button
`Set the profile's settings` with it sets those that the camera offers. The note goes away
by itself when they match, and if the button had the focus, `Take photo` gets it. The note
follows the dropdowns, so it also follows the page's read every second. The values are compared
as text, so a profile needs the camera's own names for them.

`Create` makes a profile with the name in the field `New profile`, and so does Enter in the
field. Like a photo, it first sends the changes of the exposure that wait, and makes no
profile if the camera refuses one. The line below the box then says what the profile has, and
that it can't take photos yet, or why it was not made. The new profile is in the dropdown but
isn't chosen. A second press before the answer does nothing.

`Delete profile` asks first, and the focus goes to `Keep it`. After `Delete it` nothing is
chosen, the line below the box says so, and the focus goes to the dropdown. Another choice
closes the question. A profile that was deleted elsewhere goes from the dropdown in the same
way. The camera keeps its settings. Other open pages have the old list until they are loaded
again.

Some of these buttons move the focus to another one. So a held Enter presses a button in this
box, in "Saved photos", or `Take photo`, only once, and can't go on to make or delete a
profile, take a photo or answer a question about a JPEG.

The box "Photo", below that, has the coin id, obverse or reverse, `Adjustment` and
`Take photo`. Enter in the id field takes the photo too. Without an adjustment the photo is
taken with the camera's settings as they are, also when they differ from the profile's. With
one, it is taken at the profile's shutter moved by the adjustment, and the camera's shutter is
back afterwards. The id, the side, the adjustment and the profile stay as they are after a
photo.

`Adjustment` goes from `3 stops darker` to `3 stops brighter` in 1/3 stops, with `None` in the
middle, and starts at `None`. It is disabled at `None` while `None, plain JPEG` is the profile,
since there is no shutter to adjust from. Typing another coin id puts it back at `None`, and so
does choosing `None, plain JPEG` or deleting the profile. Each time a line below `Take photo`
says so. A space around the id, the other side, a photo and another profile leave it as it is.
The question about replacing a photo names the adjustment.

Below the box a note says what became of the photo: the files and the folder, or the server's
reason. With a profile it also names it, the adjustment and the shutter that the photo was
taken at, which settings the photo had other than the profile's, and how far the background was
from the target. It warns, each time on a line of its own, when that is large, when the
sampling region is clipped, when the JPEG has the saved color in place of a measured one, when
a brighter adjustment needed a shutter slower than 1 s, when the shutter could not be put back,
when the lens was on AF, and when the white balance could not be read. If there is no JPEG for
another reason, it gives that too. The note stays when the box hides, such as when coinbench
stops during a photo. If coinbench stops answering, the note says that the photo may still have
been saved.

While a photo is taken, on every open page, the exposure controls, the magnification buttons, a
click on the picture, `Create`, `Take photo`, `Set the profile's settings` and `Measure` are
disabled. A measurement counts as a photo here, so other pages say `A photo is being taken`
during it. A page knows of its own photo from its request, and of another page's from `running`
in the status. Another page's photo shows as `A photo is being taken`, and a press during it as
`Not saved: a photo is being taken`. A question about replacing a photo stays open, its buttons
disabled until the other photo is done, and a change of the id, the side, the adjustment or the
profile closes it. The photo lasts until its JPEG is saved. The coin id, the side, the
adjustment and the profile stay usable.
A change of the exposure that hasn't been sent yet when `Take photo` is pressed is sent first,
and the page waits for every change on its way. If the camera refuses one, no photo is taken.
While the shutter's dropdown shows a value that the server lists in `slow`, a note below `Take
photo` says that the shutter is slow. The photo is taken anyway. The page has no shutter times
of its own.

A JPEG made from a saved photo counts as a job too. While one is made, on every open page, the
same controls are disabled, and so are `Make JPEG` and the buttons of its question. Another
page's JPEG shows as `A JPEG is being made`, and a press of `Take photo` during it as
`Not saved: a JPEG is being made`.

The box "Saved photos", below the box "Photo", shows whenever coinbench answers, also without a camera
and on a paused page. It hides only when coinbench stops, and the note below it stays. It has,
each on a line of its own:

- `Photo`, a dropdown of the saved photos, starting with `Choose a photo`.
- A line that says what the chosen photo has, such as
  `JPEG made with the profile side, background at 0.45`,
  `A JPEG without a photo record. coinbench doesn't know what it was made with.`,
  `No JPEG yet`, `No JPEG, only a photo record for the profile side`, why its record can't be
  read, or that two files share its name. With no photos it says `No saved photos in` and the
  folder, and with a list that can't be read, why.
- `Profile for the JPEG`, a dropdown with `Choose a profile`, `As in the photo record`, and the
  saved profiles. It is a dropdown of its own, as the one in "Profile" sets the camera and
  hides without one. Creating or deleting a profile changes both.
- `Background brightness in the JPEG`, a number field for the JPEG level, from 0.01 to 1 with
  any number of decimals. Empty keeps the profile's, and the page never fills it in. A mouse
  wheel turn over the field takes the focus from it, so the browser can't change the number
  as the page scrolls. The arrow keys still change it, as in any number field. The browser
  checks the number before anything is sent, and says what is wrong.
- `Make JPEG`, which Enter in the field presses too.

Choosing a photo with a photo record that can be loaded chooses `As in the photo record`.
For any other photo that entry can't be chosen, and the profile last chosen in this box is
chosen again, so for a row of photos without records a profile is chosen once. Before the
first choice, and after that profile is deleted, `Choose a profile` shows. Choosing a photo
empties the brightness field, as a brightness is for one JPEG. `Make JPEG` without a photo or
a profile sends nothing, and the note below the box says what to choose.

If the JPEG or a photo record without its JPEG is there already, the page asks first, names
the file, the profile and the brightness if one was typed, and the focus goes to `Keep it`.
For a JPEG without a record it adds that coinbench can't make the old one again, and for a
record that can't be read that it is replaced too. `Keep it` gives the focus back to
`Make JPEG`. A change of the photo, the profile or the brightness closes the question, and so
do deleting a profile and coinbench stopping.

The note below the box says `Making the JPEG` until the answer, so the same answer twice is
read out twice. Then it names the JPEG, the photo, the folder and the background's level, how
far the photo's background was from the profile's target, and warns when that is a lot. For a
JPEG with the saved color it gives no level or distance, and warns as the note for a photo
does. It gives the server's reason when nothing was made. After this page's JPEG the focus goes
back to the control that had it, or to `Make JPEG` if that control has gone, such as
`Replace it`.

The page reads the list of saved photos whenever the box shows, also when coinbench comes back,
after each of its photos that saved a file, and after each `Make JPEG`. It keeps the chosen photo and profile while they are
there. Another page's photos show after a reload.

There's no login. The server only listens on 127.0.0.1, and it checks the `Host`,
`Origin` and `Sec-Fetch-Site` headers, since any website open in the same browser could
otherwise send requests to it and operate the camera. Links to the page from other sites
still work.

## Testing

- The fake camera serves generated frames and photos, and can fail, disconnect or go
  out of focus on demand. Its frames show a coin on a grid with a cross in the middle,
  and when magnified, the part that was asked for. Out of focus, the whole frame is
  blurred, more for each step. The tests run everything above the driver against it,
  with the race detector on. Its photo takes as long as its shutter, and gets brighter
  with a slower one.
- The correction math is plain Go, tested with known inputs. Clipped, black and zero
  measurements have to return errors, never infinity or NaN.
- The LibRaw tests generate a small DNG with known values, because a real RAW file is too
  big to keep in the repo.
- The driver needs the real camera, so its PRs carry manual steps.
- `-fake` runs the whole thing without a camera, for working on the page.
- The page is tested in headless Chrome, which `go test` starts and ends. That Chrome keeps
  its files in a temporary folder, apart from the Chrome you use. Without
  `google-chrome-stable` those tests are skipped.

## Build order

1. Live view in the browser.
2. Exposure controls, magnified view and taking photos.
3. RAW file to corrected JPEG, including making one later.
4. Calibration, per-coin adjustment and the highlight check.

Each one is usable without the next.

## License

GPL 3 or later. Anyone can use, change and sell coinbench, but anyone who distributes a version of
it has to share their source under the same license.

LibRaw is LGPL 2.1 or CDDL 1.0. libgphoto2 is mostly LGPL, and Debian lists one file in
its core (`exif.c`) as GPL 2 or later. Both can be used from a GPL 3 program.

## Open questions

- Should the JPEG carry a color profile and camera metadata? Go's JPEG encoder
  writes neither.
- How many clipped pixels should the highlight check allow? This needs testing with real
  coins.
