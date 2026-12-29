# coinbench

Consistent, color-accurate coin photos from a copy stand and a DSLR.

> **Status:** early. So far it shows the camera's live view in a browser, magnifies
> it, shows how sharp it is, sets the exposure and takes RAW photos with a JPEG of each,
> see [Running it](#running-it). Everything else on this page is still planned.

Photographing one coin well is hard. Photographing hundreds so that they all
match is harder: the light drifts, white balance wanders, and every shiny or
dark coin fools the camera's meter. coinbench aims to take care of that, so you
can place a coin, focus, and shoot.

## What it aims to do

- **Live view in the browser**, with 5x and 10x magnification for precise manual
  focus.
- **Remote control** of shutter, ISO, aperture and capture over USB, without
  touching the camera.
- **Calibration profiles** that remember a lighting setup and bring every photo
  back to the same exposure and background.
- **Accurate color**, measured from the background in every frame and checked
  against a neutral grey card.
- **RAW first.** Get the exposure right in the camera, keep the original, and
  render a JPEG that needs as little correction as possible.
- **Adjustments for difficult coins**, so very bright or very dark surfaces keep
  their detail without disturbing the profile.

Later: automatic cropping and centering, and focus stacking.

## How it will work

A single Go program will run on your computer, drive the camera over USB, and
serve a web interface to your own browser. No cloud service and no account.

The first target is the Canon EOS Rebel T3i (EOS 600D) on Linux. Windows, macOS
and other cameras may follow.

## Running it

Set the camera's mode dial to M and the lens to MF, and set "Auto power off" to "Off" in
its menu. Plug it in over USB and switch it on. If you're copying photos off the card, let
it finish before you start coinbench. While coinbench runs, it takes the camera for itself
each time you plug it in. It also sets the camera to RAW each time, and its aspect ratio to
the shape of the sensor, and leaves them so. The camera's own JPEGs keep that shape until you
change it in its menu. Stop coinbench to copy photos.

Photos go to the computer and never to the card. For that coinbench may change the capture
target in `~/.gphoto/settings`, which the `gphoto2` command uses too.

You need Linux and Go 1.27 or newer. On Ubuntu:

    sudo apt install git g++ pkg-config libgphoto2-dev libraw-dev
    git clone https://github.com/jlegate/coinbench
    cd coinbench
    go build ./cmd/coinbench
    ./coinbench

Open the address it prints. The page shows live view, or says why it can't. `-port`
changes the port from 8080, and `-fake` runs without a camera. Stop coinbench with Ctrl-C,
which turns live view off. Don't kill it: the camera can stop answering until you switch
it off and take the battery out.

Live view pauses when the page has had no mouse, keyboard or touch input for 10 minutes, so
the camera's sensor can cool down. A button on the page starts it again.

On the page you choose the ISO, the shutter and the aperture from the values that the camera
offers. The buttons beside each one go to the next darker or brighter of those values. All
of that needs the mode dial on M, and the page says so when it isn't.

Click on the picture to magnify that spot, and click again to move there. The
magnification buttons go back to the whole frame, or magnify further.

To focus, magnify, then move the camera or turn the lens until the sharpness number under
the buttons stops rising and is back at its best. Press `Reset best` after you change the
coin. Tick `Read sharpness aloud` to have a screen reader read the number every few seconds.

To take a photo, type the coin's id in the box "Photo", choose the side and press
`Take photo`, or Enter in the id field. The RAW file is saved as `<id>-obverse` or
`<id>-reverse` with the camera's own ending, such as `.cr2`, in the folder that `-out`
names. By default that is `photos` in the folder that coinbench was started in. If the photo
is there already, the page asks whether to replace it, with its JPEG and its photo record.
While a photo is taken, the exposure and magnification controls are greyed on every open
page. While the shutter is slower than 1 s, a note below the button says so, and the photo
is still taken.
Ctrl-C during a photo or a JPEG lets it finish and saves it first.

For a very bright or dark coin, choose an `Adjustment` in the box "Photo" before
`Take photo`. It needs a profile, and moves the profile's shutter by up to 3 stops darker or
brighter, in 1/3 stops, for that photo only: the camera's shutter is back afterwards, and the
JPEG keeps the change. It goes back to `None` when you type another coin id, so both sides of a
coin get the same one. The note below the box names it and the shutter, and says when a
brighter one needed a shutter slower than 1 s. A brighter adjustment needs the profile's saved
background color: measure the sampling region and save it once first. If it clips the
background, the JPEG is made with that saved color, and the page warns.

Each photo also gets a JPEG beside the RAW file, with the same name. With
`None, plain JPEG` chosen under `Profile`, it has the white balance that the camera is set
to and is about as bright as the camera's own JPEG. With a profile, coinbench corrects the
color and the brightness from the background, and the page says how far off the exposure
was. It warns when that is a lot. When the background is too bright to correct, it warns too
and makes no JPEG, but the RAW file is kept. A brighter adjustment is the exception, as above.

Choosing a profile sets the camera to the profile's ISO, shutter and aperture. You can still
change them. While one differs from the profile's, a note below `Take photo` says which, and
the button `Set the profile's settings` puts them back. Without an adjustment, `Take photo`
uses the camera's settings as they are, and the page says afterwards what differed.

Beside each corrected JPEG, coinbench saves a photo record, `<id>-<side>.json`. It holds a
copy of the profile and the adjustment, so you can still see what the JPEG was made with after
the profile changes. A plain JPEG has none.

To make a JPEG again from a saved photo, such as with a profile that was changed, choose the
photo in the box "Saved photos" and press `Make JPEG`. This works without a camera. A photo
with a photo record starts with `As in the photo record`. For a photo without one, choose a
profile: it stays chosen for the next photos. `Background brightness in the JPEG` takes a
number from 0.01 to 1, the same as `jpegLevel` in the profile's file, for this JPEG only.
Leave it empty to keep the profile's. The page asks before it replaces a JPEG or a photo
record, and says when the old JPEG has no record and so can't be made again. coinbench never
changes the RAW file or the saved profile, and writes a new photo record with what it used.

To make a profile, type its name under `New profile` and press `Create`. It starts with the
camera's ISO, shutter and aperture. It can't take photos until it has a sampling region and a
target. Press `Set sampling region`, drag a rectangle on the picture over bare background or
type its numbers, then `Measure`. coinbench fills in `Target` and `Background brightness in the
JPEG` from that photo, or keeps the profile's own. Check or edit them, and press `Save`. If the
photo had other settings than the profile, a checkbox can store them in the profile too. You
can also edit `~/.config/coinbench/profiles/<name>.json` by hand, see
[the design](docs/design.md#what-a-profile-stores). The page shows such an edit within about a
second. While a profile is chosen, the picture outlines its sampling region, and lines in the
box give it in numbers, with the target and the JPEG brightness.
`Delete profile` deletes the chosen one, after a question.

You can start coinbench before the camera is on. While there is no camera, the page says
`No camera` and why, and coinbench keeps looking for it every few seconds. The same goes
for a camera that is unplugged, switched off or out of battery. Live view comes back by
itself, unless the page has paused. Right after you plug the camera in, the page can say
for a few seconds that it is in use by another program.

## License

GPL 3 or later. See [LICENSE](LICENSE).
