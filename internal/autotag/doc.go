// Package autotag provides the autotagging functionality for the application.
//
// The autotag functionality sets media metadata based on the media's path.
// A scene, image or gallery is tagged with the performers, studio and tags
// whose names are found in its path. A name is found in a path if the path
// contains the whole name, ignoring any '.', '-', '_' characters in the path
// between its words.
//
// For example, for a performer "foo bar", the following paths would be
// considered a match: "foo bar.mp4", "foobar.mp4", "foo.bar.mp4",
// "foo-bar.mp4", "aaa.foo bar.bbb.mp4".
// The following would not be considered a match:
// "aafoo bar.mp4", "foo barbb.mp4", "foo/bar.mp4"
//
// BulkTagger does this for batches of objects. The matching itself is in
// the match package.
package autotag
